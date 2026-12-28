# Payment Endpoints

> **Last Updated:** 2026-12-27

## 6.1 Create or Reuse Payment Intent

```http
POST /api/v1/payments/intent
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:**

```json
{
  "orderId": "order-uuid",
  "channel": "snap"
}
```

- `orderId` is required and must be a valid order belonging to the authenticated user.
- `channel` is optional and is passed to the configured payment provider. More than 100 characters are `400 VALIDATION_ERROR`.
- The header [`Idempotency-Key`](README.md#idempotency-key) is optional.

**Response:** `200 OK`

```json
{
  "data": {
    "provider": "midtrans",
    "token": "snap-token-123",
    "redirectUrl": "https://payment.example.com/pay/xxx",
    "expiresAt": "2025-12-07T10:15:00Z"
  }
}
```

- `provider` is always present (e.g. `midtrans`, `xendit`, or `unknown`).
- `token`, `redirectUrl`, and `expiresAt` are provider-dependent and may be omitted when not available.

An intent that is still pending and has not expired is returned again, also when `channel` is another one. Calls for one
order run one after the other, so two calls at the same moment give the same intent.

**Errors:**

| HTTP | Code | Meaning |
|------|------|---------|
| 400 | `BAD_REQUEST` | Malformed body, or a missing or invalid `orderId` |
| 400 or 504 | `INTENT_FAILED` | The provider or the server failed (`504`: the provider did not answer in time). Send the request again |
| 401 | `UNAUTHORIZED` | Missing or invalid token |
| 403 | `TENANT_FORBIDDEN` | The user is not a member of the store |
| 404 | `NOT_FOUND` | No such order, or an order of another customer or store |
| 409 | `RESERVATION_EXPIRED` | The order is `expired` and its stock is released. The customer must order again |
| 409 | `ORDER_NOT_PAYABLE` | The order is not `pending_payment` for another reason (already paid, cancelled), or it was made more than two hours ago and needs another payment link |
| 409 | `PROOF_UNDER_REVIEW` | The same after a transfer proof: staff are checking it. Show the message; the customer must not pay or order again |
| 409 | `INTENT_IN_PROGRESS` | Another request is still creating the intent after 20 seconds. Try again after a few seconds |
| 409 | `IDEMPOTENT_REPLAY` | The `Idempotency-Key` was already used. An intent created by the first request is still valid |

The order is checked again after the provider has answered: an order that was paid, cancelled or expired meanwhile gets
no payment link.

- `expiresAt` is the provider's own deadline. Midtrans Snap transactions are created with an
  explicit expiry equal to `PAYMENT_INTENT_EXPIRES_MIN` (default 15 minutes, rounded up to whole
  minutes) for **every** method, including virtual account and bank transfer, so the customer
  cannot pay after the local deadline.
- After an intent has expired, and while the order is still `pending_payment` (deadline + grace, see 6.4), a new call
  creates a new intent with a new deadline; the stock stays reserved. From two hours after the checkout on it is
  `409 ORDER_NOT_PAYABLE`, with a message for the customer: the order ends with its last deadline. With a transfer proof
  it is `409 PROOF_UNDER_REVIEW`: the order waits for staff, and the customer must not order again.

---

## 6.2 Get Consolidated Payment Status

```http
GET /api/v1/payments/{orderId}/status
Authorization: Bearer <token>
```

**Response:** `200 OK`

```json
{
  "data": {
    "status": "PAID"
  }
}
```

**Status values:**

- `PENDING`: no successful payment yet
- `PAID`: payment settled and the order is `paid` (or later in fulfilment)
- `REFUND_PENDING`: the payment is paid or was refunded in part, but the order is expired or cancelled (a late payment, or a paid order that staff cancelled), and the provider did not take the payment back; then it is `REFUNDED`. The money was received and must be refunded manually; see `payment.late` in [webhooks](webhooks.md). Admins list these payments with `GET /api/v1/admin/payments/refund-needed` ([admin 6.35](admin.md)); after the refund is made at the provider, `POST /api/v1/admin/payments/{id}/mark-refunded` ([admin 6.36](admin.md)) records it and the consolidated status becomes `REFUNDED`
- `FAILED`: the payment failed, or the order was cancelled before it had a payment
- `EXPIRED`: the payment link expired or was closed because the order was cancelled, or the order expired (order status
  `EXPIRED`)
- `PARTIALLY_REFUNDED`: part of the paid amount was refunded, and the order goes on
- `REFUNDED`: the whole paid amount was refunded

An order can have several payments (a new one is created after an intent expired). The status is that
of the captured payment if there is one, else of the latest payment, so an order paid through an
older invoice reads `PAID`.

Refund webhook notifications (Midtrans `refund` / `partial_refund`) are recorded as payment events
and do not change the stored status. A full refund that was made in the provider's dashboard counts as a payment that was
taken back: `status` of a cancelled order is `REFUNDED`, and staff are told. For the others the admin refund flow (`POST /api/v1/admin/returns/{returnId}/refund`,
see [customer-operations.md](customer-operations.md#refunds)) owns `status` and the refunded amount.
Once a payment is `PARTIALLY_REFUNDED` or `REFUNDED`, every later webhook for it (for example a
re-delivered `settlement`) is likewise recorded as an event only: it never moves the payment back
to `PAID` or re-settles the order. When a `PARTIALLY_REFUNDED` one is taken back, staff are told. A payment that was taken back cannot be refunded any
more (`409 PAYMENT_REVERSED`), except to record a refund from the dashboard on a return with `method: "manual"`.

**Errors:** `400 BAD_REQUEST` (invalid order id), `401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`, `404 NOT_FOUND`,
`500 STATUS_ERROR` (the status could not be read; ask again).

## 6.3 Payment instructions and proof

- `GET /api/v1/payments/{orderId}/instructions` returns the steps for the customer, the bank account and the QR address of the
  server's configuration (empty texts when it has none), and the provider and channel of the latest payment. `409 INVALID_STATE` when the
  order is not `pending_payment`.
- `POST /api/v1/payments/{orderId}/proof` accepts a multipart file `proof` of up to 5 MB and answers `201` with
  `{"data": {"id", "orderId", "filename"}}`.
  - The file is a JPEG, PNG, WebP, GIF or HEIC image or a PDF. Its content decides, not its name:
    `415 UNSUPPORTED_MEDIA_TYPE` for anything else.
  - A missing or larger file is `400 BAD_REQUEST`; a request over 5 MB and 64 KB is `413 PAYLOAD_TOO_LARGE`.
  - `409 PROOF_LIMIT_REACHED` when the order already has 10 proofs, or the customer sent 20 in 24 hours.
  - Staff with `refunds:write` get the notification `payment.proof_uploaded` for the first proof of an order.
  - `409 INVALID_STATE` when the order is not `pending_payment`.
  - Only staff can read the proofs, with `GET /api/v1/admin/orders/{id}/payment-proofs` ([admin.md](admin.md)).
- With a proof the order also stays when the provider reports that its payment expired or failed.
- An uploaded proof keeps the order from expiring for `JOB_CHECKOUT_PROOF_HOLD_HOURS` (default
  72 h) counted from the **first** proof; another upload does not extend it. An admin confirms the
  transfer with `POST /api/v1/admin/orders/{id}/confirm-payment` (see admin.md), which settles the
  order like a `PAID` callback of the provider. If nobody confirms it within the hold, the order
  expires with the normal `payment.expired` / `order.canceled` notifications (never silently,
  however old) and the ops-only `payment.proof_unreviewed` event (6.4).

## 6.4 Order expiry (worker)

The worker's `checkout_expiry` job (every `JOB_CHECKOUT_EXPIRY_INTERVAL_SEC`, default 60 s) moves a
`PENDING_PAYMENT` order to the terminal status `EXPIRED` when its payment deadline plus a grace
period has passed:

- Deadline = the latest `expiresAt` over the order's payments, or
  `createdAt + PAYMENT_INTENT_EXPIRES_MIN` when the order has no payment. Old Midtrans intents, created
  without an expiry at the provider, have a deadline of at least `createdAt + 24 h`. Grace = `JOB_CHECKOUT_EXPIRY_GRACE_SEC` (default 600 s). Until then the
  order stays payable and its stock stays reserved.
- Orders inside the proof hold (6.3) are skipped.
- On expiry: every `PENDING` payment of the order becomes `EXPIRED` (with a `payment_events` row), stock and
  flash-sale quota are released, and `payment.expired` + `order.canceled` are emitted (customer
  email, in-app notification `payment_expired` / `order_canceled`, outbound webhooks) with payload
  `{orderId, orderNumber, tenantId, paymentId?, userId?, email?, status: "EXPIRED", reason: "payment_deadline", source: "worker"}`.
- Backlog rule: orders whose deadline + grace passed more than
  `JOB_CHECKOUT_EXPIRY_SILENT_AFTER_HOURS` (default 24 h) ago are expired **silently** (no events,
  no notifications); the `payment_events` row carries `"silent": true`. Orders with a payment
  proof are never expired silently.
- An order that expires with a payment proof nobody confirmed also emits the ops-only topic
  `payment.proof_unreviewed` `{orderId, orderNumber?, tenantId, userId?, status: "EXPIRED",
  firstProofAt, proofCount, source: "worker"}` (worker warn log of the same name; counter
  `orders_expired_proof_unreviewed`). Like `payment.late` it carries no email and never produces a
  customer email or in-app notification; it is delivered to the tenant's outbound webhooks.
- A provider `expire` callback for a pending order has the same effect (order `EXPIRED`, not
  `CANCELLED`); a provider `deny`/`failure`/`cancel` callback yields `CANCELLED`. Both end the order
  only when they concern its latest payment, no other payment is pending or paid, and there is no transfer proof (see
  [webhooks](webhooks.md)).
- `EXPIRED` is final: neither the customer nor staff can change it. A new intent is `409 RESERVATION_EXPIRED`, a
  proof upload `409 INVALID_STATE`.

## 6.5 Late payments

A `PAID` callback for an order that is already `EXPIRED` or `CANCELLED` is recorded but does not
revive the order (its stock may already be sold): the payment becomes `PAID`, the order keeps its
status, no stock moves, no voucher is settled and no `order.paid` is emitted. The same applies to a
second payment for an order that another payment already settled. The webhook answers
`204`, increments `toko_payment_late_total{provider}`, logs a warning, and emits the ops-only topic
`payment.late` `{orderId, paymentId, tenantId, status: "PAID", orderStatus, userId?}`. It carries no
email and never produces a customer email or in-app notification. Ops refund the payment by hand
(RUNBOOK "Late payments"). In the admin order detail such an order shows `paymentStatus: "PAID"`
on an `EXPIRED`/`CANCELLED` order.

