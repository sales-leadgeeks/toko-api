# Webhook Endpoints

> **Last Updated:** 2026-12-27

Two kinds: the [payment](#payment-notification-webhook) and [courier](#shipping-courier-webhook) callbacks this API
receives, and the [outbound webhooks](#outbound-webhooks-domain-events) it sends to the endpoints of a store. Callbacks need
no bearer token and no CSRF token; each checks a signature or a secret.

---

## Payment Notification Webhook

```http
POST /api/v1/webhooks/payment/{provider}
Content-Type: application/json
```

The `{provider}` path parameter is the payment provider key (`midtrans`, `xendit`, or `stub`). The request body and authentication are provider-specific. The route is exempt from bearer auth and CSRF.

**Midtrans** does not send a signature header; the signature is the `signature_key` field of the body. The required body fields are `order_id`, `status_code`, `gross_amount`, `signature_key` and `transaction_status`:

```json
{
  "transaction_id": "xxx",
  "order_id": "order-uuid",
  "payment_type": "bank_transfer",
  "transaction_status": "settlement",
  "status_code": "200",
  "gross_amount": "21327000.00",
  "fraud_status": "accept",
  "signature_key": "<128 lowercase hex chars>"
}
```

| `transaction_status` | `fraud_status` | Payment status |
|---|---|---|
| `settlement`, `capture` | absent or `accept` | `PAID` |
| `settlement`, `capture` | anything else (e.g. `challenge`) | `PENDING`; Midtrans sends another notification once it is decided |
| `deny`, `failure`, `cancel`, `chargeback` | any | `FAILED` |
| `expire` | any | `EXPIRED` |
| `refund`, `partial_refund` | any | recorded as an event only; staff are told when it was not made here, and a full `refund` counts as taken back |
| `partial_chargeback` | any | recorded as an event only; staff are told |
| `pending`, others | any | `PENDING` |

A Midtrans callback names the payment by `order_id`: the id of the order for its first payment link, and `<order id>-<suffix>`
for every further one. `cancel` or `chargeback` for a payment that is already `PAID` changes nothing; it is recorded, and
staff get the notification `payment.reversed`, also for a `chargeback` after the customer was refunded. `deny` does the same when staff had confirmed the payment; otherwise it is
about an earlier try with another card and is ignored, and so is every callback whose `transaction_id` is not the one that was paid.

`signature_key = SHA512(order_id + status_code + gross_amount + ServerKey)`, a plain SHA-512 digest (not an HMAC) over the concatenated strings exactly as they appear in the body, encoded as lowercase hex. A mismatch returns `401 INVALID_SIGNATURE`.

**Xendit** authenticates with the `x-callback-token` header, compared with `XENDIT_CALLBACK_TOKEN` (the callback verification token of the Xendit dashboard). Without a configured token every Xendit callback is rejected with `401 INVALID_SIGNATURE`, and the API does not start when `PAYMENT_PROVIDER=xendit`.

```json
{
  "id": "579c8d61f23fa4ca35e52da4",
  "external_id": "order-uuid",
  "status": "PAID",
  "amount": 21327000
}
```

A Xendit callback names its invoice (`id`), so it applies to the payment of the order `external_id` that was created with that invoice, whether or not it is the latest one. A callback without `id` returns `400 WEBHOOK_INVALID`; an invoice that does not belong to the order returns `404 PAYMENT_NOT_FOUND`.

**Response:** `204 No Content`

Processing rules:

- The settlement transaction locks the order row first, so it serialises with the checkout-expiry
  job, customer cancel, admin payment confirmation and intent creation.
- `PAID` settles only for exactly the payment's amount (`payments.amount`, or the order total for a
  payment stored without one). A missing, fractional or different amount returns
  `400 AMOUNT_MISMATCH`, changes nothing, and increments
  `toko_payment_amount_mismatch_total{provider}` (alert `PaymentAmountMismatch`, RUNBOOK "Payment
  amount mismatch"). For the other statuses an amount is optional but must match when present.
- Payment rows and `payment_events` change only on a real state transition: `PAID` is applied
  unless the payment is already `PAID`/`REFUNDED`; `FAILED`/`EXPIRED` only replace `PENDING`;
  `PENDING`/`REFUNDED` callbacks never overwrite anything. A callback that changes nothing returns
  `204` and emits nothing, so retries and duplicate callbacks (Midtrans `capture` + `settlement`)
  are idempotent.
- `PAID` for a `PENDING_PAYMENT` order: order `PAID` through the status guard, reservations and
  flash-sale quota committed, voucher settled, `order.paid` emitted once. Voucher settlement (the
  `voucher_usages` row and the `used_count` increment) runs inside the same transaction (vouchers
  are last in the lock order), so a failed or rolled-back settlement leaves no voucher usage
  behind; a voucher failure answers `503 SETTLEMENT_ERROR` and the provider retries.
- `PAID` for an order that is no longer `PENDING_PAYMENT` (`EXPIRED`, `CANCELLED`, or a second
  payment for a `PAID` order): late-payment path (payment.md 6.5). The payment is stored as `PAID`
  because the money arrived, the order is left as it is (no stock or voucher settlement, no
  `order.paid`), the ops-only `payment.late` event is emitted (no email in its payload) and the
  response is still `204`. `GET /payments/{orderId}/status` then reports `REFUND_PENDING` (an order
  that another payment already settled stays `PAID`; the second payment gets an extra
  `payment_events` row with `event: "webhook.duplicate_capture"`); admins
  list these payments with `GET /api/v1/admin/payments/refund-needed` ([admin 6.35](admin.md)) and,
  after refunding at the provider, record it with `POST /api/v1/admin/payments/{id}/mark-refunded`
  ([admin 6.36](admin.md)). Each late payment increments
  `toko_payment_refund_needed_total{provider,reason="order_not_payable"}` (alert
  `PaymentRefundNeeded`) and `toko_payment_late_total{provider}`.
- Refund notifications (`REFUNDED`, `PARTIALLY_REFUNDED`), and any notification for a payment that
  is already (partially) refunded, are recorded as `payment_events` only: the payment, order and
  voucher are not touched and no event is emitted. Staff get `payment.reversed` when a partly refunded payment is
  taken back, and when a refund was not made here. `REFUNDED` is therefore terminal; it is written
  only by the admin refund flows (including mark-refunded).
- `EXPIRED` for a pending order: order `EXPIRED`, stock released, `payment.expired` +
  `order.canceled`. `FAILED`: order `CANCELLED`, stock released, `payment.failed` + `order.canceled`.
  Stock is released only when this callback terminated the order.
- `EXPIRED` and `FAILED` end the order only when the callback concerns the order's latest payment and
  no other payment of the order is `PENDING` or paid, and the customer uploaded no transfer proof. Otherwise only that payment changes, and the
  checkout-expiry job ends the order once the deadlines of all its payments have passed. For a
  payment that is not the latest one, or for a paid order, nothing is emitted: the customer is not
  told about an invoice they no longer need.

**`order.canceled` emitters.** Payloads carry `orderId`, `tenantId`, `status`, plus `userId` and
`email` when the order has a customer. There is no `email` when a customer who never confirmed the
address cancelled the order. Events are emitted only after the change commits.

| Emitter | `status` | Extra keys |
|---------|----------|------------|
| Payment webhook (`FAILED` / `EXPIRED` notification for a pending order) | payment status (`FAILED` / `EXPIRED`) | `paymentId` |
| Checkout-expiry job (payment deadline + grace passed; see [checkout](checkout.md)) | `EXPIRED` | `paymentId?`, `orderNumber?`, `reason: "payment_deadline"`, `source: "worker"` |
| Admin `PATCH /admin/orders/{id}/status` to `CANCELLED` | `CANCELLED` | `source: "admin"` |
| Customer `POST /orders/{orderId}/cancel` | `CANCELLED` | `source: "customer"` |

**`return.*` events.** `return.requested`, `return.approved`, `return.rejected`,
`return.received`, `return.canceled` and `return.refunded` are emitted when a return changes
to that status. The aggregate is the order. Payloads carry `returnId`, `orderId`, `tenantId`
and `status`, plus `orderNumber`, `userId` and `email` when known. `return.refunded` adds
`refundId`, `refundAmount` and `refundStatus` (`SUCCEEDED`, or `PENDING` while the gateway
still processes it). Endpoints without a list of topics receive them too.

- Replay protection: the key `wh:<provider>:sha256(body)` is kept only when the request succeeded
  (2xx). After a failed request (4xx/5xx other than `409 REPLAY`) the provider's retry with the same
  body is processed again.

**Common Error Response:**

```json
{
  "error": {
    "code": "INVALID_SIGNATURE",
    "message": "signature verification failed"
  }
}
```

Error messages are fixed texts. The cause (provider, Redis or database error) is only in the API log.

Common error codes: `PAYMENT_NOT_CONFIGURED`, `PROVIDER_NOT_SUPPORTED`, `INVALID_BODY`, `WEBHOOK_INVALID`, `INVALID_SIGNATURE`, `REPLAY`, `REPLAY_STORE_ERROR`, `INVALID_ORDER_ID`, `ORDER_NOT_FOUND`, `PAYMENT_NOT_FOUND`, `AMOUNT_MISMATCH`, `SETTLEMENT_ERROR`.

### Outbound webhooks (domain events)

An event goes to the active endpoints of its store. Platform admins manage them with `/api/v1/admin/webhooks`
([admin.md 6.10](admin.md#610-create-webhook-endpoint)). Events are sent only when something really changed, after the
change is stored.

**Topics:** `order.created`, `order.paid`, `order.canceled`, `payment.failed`, `payment.expired`, `payment.late` and
`payment.proof_unreviewed` (for staff, see [payment.md](payment.md#65-late-payments)), `shipment.shipped`,
`shipment.out_for_delivery`, `shipment.delivered`, `return.requested`, `return.approved`, `return.rejected`,
`return.received`, `return.canceled`, `return.refunded`, `product.price_changed`, `product.stock_changed` and
`product.status_changed` ([admin.md 6.28](admin.md#628-product-domain-events-webhooks)). An endpoint without topics gets all of
them. `alert.*` and `cart.reminder` are messages to one customer and are never sent.

**Request:** a `POST` with this body and these headers:

```json
{ "eventId": "event-uuid", "topic": "order.paid", "occurredAt": "2026-12-27T08:01:00Z", "data": { "orderId": "order-uuid" } }
```

| Header | Value |
|---|---|
| `X-Event-ID` | the `eventId` |
| `X-Idempotency-Key` | the id of the delivery, the same for every attempt |
| `X-Timestamp` | Unix seconds of this attempt |
| `X-Signature` | HMAC-SHA256 with the secret of the endpoint over `<X-Timestamp>.<X-Event-ID>.<body>`, as lower-case hex |

Check the signature over the bytes you received, before you read them. Refuse an old timestamp.

**Answer** with any `2xx`. Anything else, a redirect or no answer within 5 seconds (`WEBHOOK_REQUEST_TIMEOUT_MS`) is a
failure. The next attempt follows after 5 seconds, then the wait doubles each time (`WEBHOOK_BACKOFF_BASE_SEC`). After 6
attempts (`WEBHOOK_DEFAULT_MAX_ATTEMPTS`) the delivery waits for a [replay](admin.md#615-replay-webhook-delivery) by
hand. When your server answers `5xx` or not at all, one attempt sends up to 5 requests within about 3 seconds
(`RETRY_MAX_ATTEMPTS`); after 5 failures in a row nothing is sent for 30 seconds, and the attempts of that time count as
failed. An event can arrive twice and out of order: remember the `eventId`.

---

## Shipping Courier Webhook

```http
POST /api/v1/webhooks/shipping/{courier}
Content-Type: application/json
X-Webhook-Secret: <SHIPPING_WEBHOOK_SECRET>
```

The `{courier}` path parameter identifies the shipping provider (e.g. `jne`, `sicepat`). The payload can be sent as JSON or as query parameters; the handler accepts both and merges them.

**Authentication:** the courier must send the shared secret configured in `SHIPPING_WEBHOOK_SECRET` in the `X-Webhook-Secret` header (compared in constant time). The check runs before replay protection and before any database work.

- Secret configured, header missing or different: `401 UNAUTHORIZED`.
- Secret not configured: the request is accepted only when `APP_ENV=development` (the API logs a warning for every such request); in every other environment it is rejected with `401 UNAUTHORIZED` (fail closed). The API also logs a startup warning whenever the secret is unset, because `APP_ENV` defaults to `development`.

**Request body (JSON):**

```json
{
  "orderId": "order-uuid",
  "trackingNumber": "JP1234567890",
  "externalStatus": "in_transit",
  "description": "Paket telah tiba di transit hub Jakarta",
  "location": "Jakarta",
  "occurredAt": "2025-12-07T10:00:00Z"
}
```

**Query parameter alternative:**

```http
POST /api/v1/webhooks/shipping/jne?orderId=order-uuid&tracking=JP1234567890&status=in_transit&description=Paket%20telah%20tiba&location=Jakarta&occurredAt=2025-12-07T10:00:00Z
```

**Fields:**

- `orderId`: required, the id of the order (a UUID, not the order number)
- `externalStatus` (in the query: `status`): required, see below
- `trackingNumber` (in the query: `tracking`): accepted, but not compared with the shipment
- `description`, `location`: optional texts for the customer
- `occurredAt`: optional, RFC 3339; without it, the time of the callback

A body that is not valid JSON counts as empty.

**Recognised external status labels** (case-insensitive):

- `picked`, `pickup` → `PICKED`
- `shipped`, `in_transit`, `in-transit` → `SHIPPED`
- `out_for_delivery`, `out-for-delivery` → `OUT_FOR_DELIVERY`
- `delivered` → `DELIVERED`

Any other status is `400 BAD_REQUEST`. A shipment only moves forward, in the order of this list, and may leave out
steps; the same status can come again. A step back is `409 INVALID_STATE`. `shipment.*` events, mails and
notifications come only when the status changed.

**Response:** `204 No Content`

The tracking event, the shipment and the status of the order change together, or not at all.

| HTTP | Code | Meaning |
|---|---|---|
| 400 | `BAD_REQUEST` | No or an invalid `orderId`, or no known status |
| 401 | `UNAUTHORIZED` | Missing or wrong `X-Webhook-Secret` |
| 404 | `NOT_FOUND` | The order has no shipment |
| 409 | `REPLAY` | The same body and query arrived from this courier less than 10 minutes ago (`SHIPPING_TRACK_REPLAY_TTL_SEC`) and was recorded |
| 409 | `INVALID_STATE` | The shipment cannot take this status now (see above) |

---

## Shipment tracking poller (worker)

Besides courier webhooks, the worker's `shipment_tracking` job polls the carrier (RajaOngkir
waybill) for shipments in `SHIPPED` / `OUT_FOR_DELIVERY`. It applies only forward changes
(`SHIPPED` → `OUT_FOR_DELIVERY` → `DELIVERED`) through the same service path as this webhook, so
shipment events, order status, customer email and `shipment.*` events behave identically. Polled
events have `occurredAt` = carrier time (WIB converted to UTC), `description`/`location` from the
carrier and `rawPayload` `{source: "tracking_poll", status, description, location, occurredAt}`.
`DELIVERED` is taken only from the carrier's delivered flag / delivery status, never from manifest
text. Events older than `SHIPMENT_TRACK_SILENT_AFTER_HOURS` (default 48 h) are recorded without
customer notifications or domain events.

