# Returns & Support

> **Last Updated:** 2026-12-27

Customer endpoints need a signed-in member of the store and show only the caller's own rows. Staff endpoints need
the permission in the table. A row that does not exist, or belongs to another store or customer, is `404 NOT_FOUND`.

| Endpoint | Who |
|---|---|
| `POST /api/v1/orders/{orderId}/returns` | customer |
| `GET /api/v1/returns`, `GET /api/v1/returns/{returnId}` | customer |
| `GET /api/v1/admin/returns` | `returns:read` |
| `PATCH /api/v1/admin/returns/{returnId}` | `returns:write` |
| `POST /api/v1/admin/returns/{returnId}/refund` | `refunds:write` |
| `GET`/`POST /api/v1/support/tickets` | customer |
| `GET`/`POST /api/v1/support/tickets/{ticketId}/messages` | customer |
| `GET /api/v1/admin/support/tickets`, `GET /api/v1/admin/support/tickets/{ticketId}/messages` | `support:read` |
| `PATCH /api/v1/admin/support/tickets/{ticketId}`, `POST /api/v1/admin/support/tickets/{ticketId}/messages` | `support:write` |
| `GET .../events`, `POST .../read` of a ticket | see [Live Updates](realtime.md) |

Requesting a return and refunding one accept an optional [`Idempotency-Key`](README.md#idempotency-key).

## Support tickets

- `POST /api/v1/support/tickets` takes `{"subject", "message", "orderId"?}` (`orderId` is the id or the number of an own order): at most 200 and 10,000 characters
  (`400 VALIDATION_ERROR`), and an order of the caller. A new ticket is `OPEN`.
- A message of the customer sets the status to `PENDING_AGENT`, a message of staff to `PENDING_CUSTOMER`. This also
  opens a `RESOLVED` or `CLOSED` ticket again.
- `PATCH` takes `{"status"}` with any of `OPEN`, `PENDING_CUSTOMER`, `PENDING_AGENT`, `RESOLVED`, `CLOSED`.
- The lists have the latest activity first and take `status`, `page` and `limit` ([paging](README.md#pagination)).
  Messages come in the order they were written, the last 200 of a ticket, or fewer
  when they have more than 200,000 characters together.

## Returns

`POST /api/v1/orders/{orderId}/returns` (the id or the number of the order) takes `{"reason", "notes"?}`, each at most 2000 characters. The order must be `PAID`, `SHIPPED` or
`DELIVERED` (`409 RETURN_NOT_ALLOWED` otherwise). An order has one open return at a time (`409 RETURN_EXISTS`).

`GET /api/v1/returns` lists all returns of the customer, newest first. `GET /api/v1/admin/returns`
accepts `status`, `page` and `limit` (default 20, at most 100) and returns `pagination`;
without `page` and `limit` it lists every return. A return whose customer deleted the account
has no `userId`.

Each return in `GET /api/v1/admin/returns`, `GET /api/v1/returns` and `GET /api/v1/returns/{returnId}` has a `refund`
field, `null` when the return has no refund:

```json
"refund": {
  "id": "<uuid>",
  "status": "SUCCEEDED",
  "amount": 40000,
  "providerRef": "rfd-...",
  "settled": true,
  "currency": "IDR",
  "createdAt": "2026-10-18T10:00:00Z",
  "updatedAt": "2026-10-18T10:00:05Z",
  "providerStatus": "SUCCEEDED",
  "attempt": 0
}
```

- `status`: `PENDING` | `SUCCEEDED` | `FAILED`.
- `settled`: only `true` means local records were finalised (money moved). `amount` may be less
  than the order total (partial refund).
- `PENDING` + `settled: false`: a gateway call is in flight or its outcome is unknown; retry the refund.
- `FAILED`: the gateway rejected the last attempt; a retry uses a new gateway key.
- `providerStatus` (nullable) and `attempt` appear on the admin list only. `providerStatus` is
  `UNKNOWN` when the last gateway call had no definite outcome, otherwise the gateway status or
  rejection code. `attempt` counts gateway keys used before the current one (starts at 0).

### `PATCH /api/v1/admin/returns/{returnId}`

Body `{"status": "APPROVED" | "REJECTED" | "RECEIVED" | "CANCELLED"}`. Any order of these is allowed. Refusals:

| HTTP | code | when |
|---|---|---|
| 409 | `RETURN_REFUND_PENDING` | the return has a refund in flight, with an unknown outcome, or accepted by the gateway but not recorded. Details `{refundId, refundStatus}`. Retry the refund first. |
| 409 | `REFUND_ALREADY_ISSUED` | the return is `REFUNDED`; its status can no longer change. |
| 409 | `RETURN_EXISTS` | the change would open this return again, and the order has another open one. |

A `FAILED` refund does not block status changes.

The customer gets a mail when a return is requested, changes its status or is refunded
([notifications](notifications.md)). Saving the status it already has sends nothing.

## Refunds

### `POST /api/v1/admin/returns/{returnId}/refund`

Permission `refunds:write`, audit-logged. Headers: `Authorization: Bearer <token>`, optional `Idempotency-Key`.

Request body (optional, `Content-Type: application/json`):

```json
{ "amount": 40000, "reason": "damaged item" }
```

- `amount` (integer, IDR, optional): defaults to the remaining refundable amount of the order's
  payment. Must be `> 0` and at most that amount. Refunds of other returns that are still in
  progress are already deducted from it.
- `reason` (string, optional, at most 500 characters): defaults to `customer return`. Sent to the
  gateway (Midtrans `reason`, Xendit `metadata.note`).
- `method` (string, optional): `gateway` (default) or `manual`, which records a refund that staff already paid by hand
  and sends nothing to a gateway.
- No body (or `{}`) refunds everything that is left.

One refund per return. An order can have several returns over time (one open at a time), so it
can be refunded in parts: the payment becomes `PARTIALLY_REFUNDED` while
`0 < refundedAmount < paid amount`, and `REFUNDED` when everything is refunded.

`200 OK`:

```json
{
  "data": {
    "id": "<refund uuid>",
    "returnId": "<uuid>",
    "orderId": "<uuid>",
    "provider": "xendit",
    "providerRef": "rfd-...",
    "amount": 40000,
    "status": "SUCCEEDED",
    "refundedAmount": 40000,
    "refundableAmount": 60000,
    "paymentStatus": "PARTIALLY_REFUNDED",
    "createdAt": "2026-10-18T10:00:00Z"
  }
}
```

- `status`: `SUCCEEDED` | `PENDING` (accepted by the gateway, settles asynchronously; local
  records are final either way).
- `paymentStatus`: `PARTIALLY_REFUNDED` | `REFUNDED`.
- `refundedAmount` is cumulative for the order's payment; `refundableAmount` is what is left.

Errors (`{"error": {"code", "message", "details"}}`):

| HTTP | code | when |
|---|---|---|
| 400 | `BAD_REQUEST` | invalid return id, malformed body, `amount <= 0`, `reason` over 500 characters |
| 404 | `NOT_FOUND` | return not in this tenant |
| 409 | `REFUND_NOT_ALLOWED` | return status is not `APPROVED`/`RECEIVED` |
| 409 | `REFUND_ALREADY_ISSUED` | this return already has a recorded refund |
| 409 | `PAYMENT_NOT_REFUNDABLE` | no `PAID`/`PARTIALLY_REFUNDED` payment for the order |
| 409 | `PAYMENT_REVERSED` | the provider took the payment back already, for example after a chargeback: do not pay the customer, reject the return. When somebody refunded it in the provider's dashboard, record it with `method: "manual"` and without an amount |
| 409 | `REFUNDED_OUTSIDE` | a part of the payment was refunded in the provider's dashboard, and the request has no `method`, or `manual` without an `amount`: record that part with `method: "manual"` and its `amount`, or send `method: "gateway"` to refund more |
| 409 | `REFUND_EXCEEDS_REFUNDABLE` | `amount` is more than what is left, or nothing is left. Details `{requested, refundable, refunded, reserved}` (see below) |
| 409 | `REFUND_IN_PROGRESS` | another request for this return is calling the gateway (retry in about 60 s); or the previous attempt has an unknown outcome and the body `amount` differs from it (details `{refundId, pendingAmount}`: retry with that amount or without a body); or message "refund state requires reconciliation by an operator" (details `{refundId}`): the refunds row cannot be resolved by the API (payment provider changed since the unknown-outcome attempt, or no payment for an accepted refund); retrying does not help, an operator must reconcile it with the gateway |
| 409 | `REFUND_UNSUPPORTED` | the payment provider has no refund support, or the money came by bank transfer. Pay the customer back by hand and send `method: "manual"` |
| 409 | `IDEMPOTENT_REPLAY` | the first request with this `Idempotency-Key` is still running or succeeded |
| 502 | `REFUND_FAILED` | gateway rejected or did not answer; `message` says which, with the gateway's error code (e.g. `INSUFFICIENT_BALANCE`). The gateway's own text is in the server log and in `refunds.failure_reason`. Details `{refundId, retryable}` (see below) |
| 500 | `REFUND_RECORD_FAILED` | gateway accepted but local records were not finalised. Details `{refundId, providerRef}`. Retry the same request to complete it |
| 500 | `INTERNAL` | database error before the gateway was called |

`REFUND_EXCEEDS_REFUNDABLE.details`: `refunded` is what the payment has already returned,
`reserved` is the total of **other** returns' refunds of the same payment that can still move money
(in flight, unknown outcome, or accepted by the gateway but not recorded), and
`refundable = paid amount - refunded - reserved`. A rejected (`FAILED`) refund reserves nothing.
When `reserved > 0`, finish or retry the other refund first; what it does not use becomes
refundable again.

`REFUND_FAILED.details.retryable`:

- `false`: the gateway definitively rejected the refund (e.g. Midtrans `412` "Merchant cannot
  modify the status of the transaction", Midtrans `202` denied, Xendit `INSUFFICIENT_BALANCE`).
  No money moved. Fix the cause, then retry; the retry uses a new gateway key.
- `true`: the outcome is unknown (timeout, gateway 5xx, a Midtrans body `status_code` of 5xx even
  under HTTP 200, Midtrans `201`, Xendit `409` duplicate or in-progress, or a failed lookup or local
  configuration error while retrying an unknown-outcome key). Retry as is. The retry first asks the gateway whether the previous key was
  applied (Midtrans transaction status `refunds[].refund_key`, Xendit refund list
  `reference_id`) and only then re-sends the **same** key with the same amount and reason, so
  money cannot move twice. The return stays locked (`RETURN_REFUND_PENDING`) until a retry
  resolves it.

**Retry rules.** The request is safe to send again, after an error also with the same
`Idempotency-Key`. A retry completes `REFUND_RECORD_FAILED` without a second gateway call.

**Gateway keys.** Each attempt uses `rf-<refundId>-<attempt>`: Midtrans `refund_key`, Xendit
`idempotency-key` header and `reference_id`. Xendit refunds address the payment by
`payment_request_id` when the stored payment token starts with `pr-`, otherwise by `invoice_id`
(this integration stores the Xendit invoice id).

**Webhooks.** Midtrans `refund` / `partial_refund` notifications are recorded as payment events
and do not change the payment status; the admin refund flow is the only writer of
`payments.status` (refund values) and the refunded amount.

**Data semantics for reporting.** A `refunds` row is written as `PENDING` before the gateway is
called. Only rows with `settled_at IS NOT NULL` represent money that moved, and `amount` may be a
partial amount. Revenue reports must not exclude a whole order just because a non-`FAILED`
refunds row exists.
