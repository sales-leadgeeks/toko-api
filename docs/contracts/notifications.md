# In-App Notifications

> **Last Updated:** 2026-12-27

Per-user in-app notifications. Notifications are created automatically as a side
effect of order and shipment lifecycle events (see [Webhooks](webhooks.md) for
the underlying domain topics) and read back through the endpoints below.

**Delivery model.** Every lifecycle event is first stored in `domain_events`
(which doubles as an outbox) and then fanned out to webhooks, in-app
notifications, transactional email and web push. The API responds before email
and push are sent: they are queued (`email-delivery`, `push-delivery`) and
delivered by `cmd/worker` with retries and a dead-letter queue. If fan-out
fails or the process crashes before it completes, the worker's outbox relay
re-dispatches the event (after 30 s, for up to 24 h, at most 10 attempts).
Fan-out is idempotent per event: an in-app notification is created at most once
per event and user (unique `(event_id, user_id)`), and email/push tasks are
deduplicated by event id while queued and for the relay window (24 h) after
they complete, so a re-dispatch never sends the same email or push twice. A
push that reached at least one of the user's devices is not retried for the
devices that failed. Shipment emails are produced only by this event path;
the `NOTIFY_ON_SHIPPED`, `NOTIFY_ON_OUT_FOR_DELIVERY` and `NOTIFY_ON_DELIVERED`
flags still gate them (together with `NOTIFY_EMAIL_ENABLED` and the per-topic
toggles), so a shipment status change sends one email, not two. Web push is
documented in [Web Push](push.md).

**Email.** Mail is written in the customer's language (`locale` of `GET /auth/me`,
Indonesian or English), as HTML with a plain-text part. It names the order by its
number and links to the storefront.

To addresses that nobody has confirmed the server sends at most 1000 mails about orders in an hour
(`RATE_LIMIT_UNCONFIRMED_MAIL`) and 300 alerts (`RATE_LIMIT_UNCONFIRMED_ALERT_MAIL`). More are tried again for an hour
and a half and then wait as dead letters. Other spellings of one inbox (`budi+1@example.com`, dots at
Gmail) get 20 a day together (`RATE_LIMIT_INBOX_MAX`); more are not sent.

| Mail | Sent | Can the customer switch it off? |
|---|---|---|
| Order created, paid, cancelled; payment failed, expired | once per event; not to a customer who cancelled the order without ever confirming the address | no, it is part of the sale |
| Return requested, approved, rejected, received, cancelled, refunded | once per event | no, it is part of the sale |
| Shipped, out for delivery, delivered | once per event | yes: `orderUpdates` of `PUT /users/me/privacy` |
| Back in stock, price drop | once per subscription | yes: the alert, or `types.stock_updates` of the push preferences |
| Verify address | after the registration, and on request | |
| Reset password | on request | |
| Choose a password | to somebody who becomes staff for the first time | no |
| Password changed, two-factor sign-in on or off, account deleted (to a confirmed address) | at once, by the API | no, it protects the account |
| Newsletter | see [Newsletter](newsletter.md) | yes: the link in every mail |

The operator can switch off each mail about an event with
`NOTIFY_EMAIL_TOPIC_<TOPIC>=false`, for example `NOTIFY_EMAIL_TOPIC_RETURN_APPROVED`.
Orders without a customer account, also after the account was deleted, get no mail. A
refund the payment gateway refused sends none either: staff see it and try again.

All endpoints require a Bearer token and are tenant-scoped: a user only ever
sees the notifications of their own account in the store of the request.

## Notification object

```json
{
  "id": "b3f1c8a0-1111-2222-3333-444455556666",
  "type": "order_paid",
  "title": "Pembayaran diterima",
  "body": "Pembayaran pesanan Anda telah kami terima.",
  "data": { "orderId": "order-uuid", "topic": "order.paid" },
  "read": false,
  "readAt": null,
  "createdAt": "2026-07-22T10:00:00Z"
}
```

| Field       | Type             | Description                                              |
|-------------|------------------|----------------------------------------------------------|
| `id`        | string (uuid)    | Notification identifier.                                  |
| `type`      | string           | Kind, see the table below. New kinds can be added, so show an unknown one by its `title` and `body`. |
| `title`     | string           | Short headline, safe to display as-is.                   |
| `body`      | string           | Longer message body.                                     |
| `data`      | object           | Arbitrary JSON context; always present (`{}` if empty).  |
| `read`      | boolean          | `true` once the notification has been marked read.       |
| `readAt`    | string \| null   | RFC 3339 timestamp the notification was read, or `null`. |
| `createdAt` | string           | RFC 3339 creation timestamp.                              |

### Notification types

| `type`                     | Emitted when                          |
|----------------------------|---------------------------------------|
| `order_paid`               | Payment for an order is confirmed.    |
| `order_canceled`           | An order is canceled.                 |
| `payment_failed`           | A payment attempt fails.              |
| `payment_expired`          | A payment window expires.             |
| `shipment_shipped`         | A shipment is handed to the courier.  |
| `shipment_out_for_delivery`| A shipment is out for delivery.       |
| `shipment_delivered`       | A shipment is delivered.              |
| `cart.reminder`            | A cart was left (only for customers who switched reminders on); `data: {cartId, topic}`, link to `/cart`. |
| `back_in_stock`            | A product/variant the user subscribed to is sellable again (see [Product Alerts](alerts.md)). |
| `saved_search.match`       | New products match a saved search with its alert on (see [Search](search.md#alerts)). |
| `payment.proof_uploaded`   | For staff with `refunds:write`: the first transfer proof of an order (`adminOrderId`, `orderNumber`). |
| `payment.reversed`         | For staff with `refunds:write`: the provider took a captured payment back, or a part of it, or a refund was made in its dashboard (`adminOrderId`, `orderNumber`, `paymentId`). The text says what to do, and `paymentReversed` of the order whether it is blocked; a second one can say that the payment was received after all. |
| `refund.failed`            | For staff with `refunds:write`: the payment provider gave up a refund it had accepted. `data` has `returnId`, `adminOrderId`, `refundId`, `amount` and `code`; the return is `APPROVED` again, or `CANCELLED` when the order has another open return. |
| `inventory.low_stock`      | For staff with `inventory:read`: a variant reached its low-stock threshold ([Admin](admin.md#641-low-stock-alerts)). `data` has `variantId`, or `count` when more than 10 did at once. |
| `loyalty_points_earned`    | A delivered order gave points. `data`: `{orderId, points}` (see [Loyalty](loyalty.md)). |
| `loyalty_referral_reward`  | A referral was rewarded. `data`: `{points}`. |
| `price_drop`               | A subscribed product/variant price fell below the price at subscribe time (see [Product Alerts](alerts.md)). |

---

## List notifications

```http
GET /api/v1/notifications?page=1&limit=20
Authorization: Bearer <token>
```

Returns the user's notifications, most recent first.

**Query parameters**

| Name    | Default | Notes                          |
|---------|---------|--------------------------------|
| `page`  | `1`     | 1-based page number.           |
| `limit` | `20`    | At most `100`.                 |

**Response:** `200 OK`
```json
{
  "data": [
    {
      "id": "b3f1c8a0-1111-2222-3333-444455556666",
      "type": "shipment_delivered",
      "title": "Pesanan tiba",
      "body": "Pesanan Anda telah sampai di tujuan.",
      "data": { "orderId": "order-uuid", "topic": "shipment.delivered" },
      "read": false,
      "readAt": null,
      "createdAt": "2026-07-22T10:00:00Z"
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 1
  }
}
```

---

## Unread count

```http
GET /api/v1/notifications/unread-count
Authorization: Bearer <token>
```

Lightweight endpoint for a badge counter.

**Response:** `200 OK`
```json
{ "unread": 3 }
```

---

## Mark one as read

```http
POST /api/v1/notifications/{id}/read
Authorization: Bearer <token>
```

The answer is the same for a notification that is already read, unknown or
somebody else's.

**Response:** `200 OK`
```json
{ "read": true }
```

---

## Mark all as read

```http
POST /api/v1/notifications/read-all
Authorization: Bearer <token>
```

Marks every unread notification for the user as read.

**Response:** `204 No Content`

---

## Errors

| Status | `code`             | When                                   |
|--------|--------------------|----------------------------------------|
| `401`  | `UNAUTHORIZED`     | Missing or invalid access token.       |
| `400`  | `MISSING_TENANT`   | Tenant context could not be resolved.  |
| `400`  | `INVALID_ID`       | Notification id is not a valid UUID.   |
| `500`  | `LIST_FAILED` / `COUNT_FAILED` / `MARK_FAILED` | Unexpected persistence error. |
