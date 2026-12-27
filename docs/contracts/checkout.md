# Checkout Endpoints

> **Last Updated:** 2026-12-27

## 4.1 Create Order (Checkout)

```http
POST /api/v1/checkout
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:**
```json
{
  "cartId": "cart-uuid",
  "shippingAddressId": "address-uuid",
  "shippingService": "jne-reg",
  "shippingCost": 15000,
  "paymentMethod": "bank_transfer",
  "notes": "Please call before delivery"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `cartId` | string (uuid) | Yes | ID of the cart to check out |
| `shippingAddressId` | string (uuid) | Yes | ID of the user's saved shipping address. Must belong to the authenticated user. |
| `shippingService` | string | Yes | Shipping service id `<courier>-<service>` (e.g. `jne-reg`), built from the shipping quote (`courier` + `service`). The server prices it; an id without a courier prefix or with an unknown courier or service is `400 SHIPPING_SERVICE_INVALID`. |
| `shippingCost` | integer | No | The cost in IDR the shopper was shown (the *expected* cost). It is never charged: the server quotes the rate again from the address city and `shippingService` and charges that. If sent and different, the request fails with `409 SHIPPING_COST_CHANGED`. Omit it to accept the server rate. |
| `paymentMethod` | string (enum) | Yes | One of the payment methods listed below. |
| `notes` | string | No | Optional order notes (max 500 chars). |

**Shipping pricing.** The destination is the stored address row's `city` (an empty city is `400 BAD_REQUEST`), the package weight is a server setting, and rates come from the same quoter (15-minute cache) as `POST /carts/{id}/quote/shipping`, so a rate the shopper was quoted is the rate checkout charges. The order's `shipping_option` JSON is stored as `{courier, service, etd, cost}`, where `service` is the provider's value (e.g. `REG`, not `jne-reg`) and `cost` is the quoted price. A provider failure is `502 SHIPPING_UNAVAILABLE`; there is no fallback to the client's value. If no shipping provider is configured the API answers `503 UNAVAILABLE`.

**Response:** `201 Created`
```json
{
  "data": {
    "orderId": "order-uuid",
    "orderNumber": "ORD-20251207-001",
    "status": "pending_payment",
    "total": 21135000,
    "currency": "IDR",
    "paymentMethod": "bank_transfer",
    "paymentUrl": "https://payment.gateway.com/pay/xxx",
    "paymentExpiry": "2025-12-08T10:00:00Z",
    "createdAt": "2025-12-07T10:00:00Z"
  }
}
```

| Field | Type | Description |
|-------|------|-------------|
| `orderId` | string (uuid) | Internal order ID |
| `orderNumber` | string | Human-readable order number, format `ORD-YYYYMMDD-NNN` (see below) |
| `status` | string | Order status (lowercase, see status flow) |
| `total` | integer | Total amount in IDR (subtotal - discount + tax + shipping) |
| `currency` | string | Currency code, always `IDR` |
| `paymentMethod` | string | Echo of the request `paymentMethod` |
| `paymentUrl` | string | Payment gateway redirect URL. May be empty string if the payment provider is not configured. |
| `paymentExpiry` | string (date-time) \| null | When the payment intent expires (typically 15 min). `null` if no intent was created. |
| `createdAt` | string (date-time) | Order creation timestamp |

### Order Number Format

`orderNumber` follows the pattern `ORD-YYYYMMDD-NNN`:
- `YYYYMMDD` — the UTC date of order creation
- `NNN` — a zero-padded sequence number starting at `001`, incremented per order within the same UTC day. Numbers are unique but may have gaps: a checkout that fails late uses up its number

Example: the first order on 2025-12-07 is `ORD-20251207-001`, the second is `ORD-20251207-002`.

### Payment Methods

- `bank_transfer` - Bank Transfer
- `virtual_account` - Virtual Account
- `credit_card` - Credit Card
- `ewallet_gopay` - GoPay
- `ewallet_ovo` - OVO
- `ewallet_dana` - DANA

Requests with a `paymentMethod` not in this list are rejected with `400 BAD_REQUEST`.

### Payment Provider Behavior

On successful checkout, the backend automatically creates a payment intent via the configured provider (Midtrans or Xendit):
- `paymentUrl` — the provider's redirect URL for the customer to complete payment
- `paymentExpiry` — when the intent expires (default 15 minutes; for Midtrans this is also the provider-side deadline for every method, including VA and bank transfer)

If no payment provider is configured or intent creation fails, the order is still created with status `pending_payment`. In this case `paymentUrl` is an empty string and `paymentExpiry` is `null`. The provider error is logged server-side (`checkout: payment intent not created`) and the response is still `201 Created`; the stock reservation is kept (released by the checkout-expiry job if the order is never paid). The customer can retry payment via `POST /api/v1/payments/intent` while the reservation is live. Once the reservation has expired (default 15 minutes, `PAYMENT_INTENT_EXPIRES_MIN`), that call returns `409 RESERVATION_EXPIRED`, releases the stock and cancels the order, so the customer must order again.

### Expired orders and `order.canceled`

Checkout does not sweep other orders' reservations. An unpaid order keeps its stock reserved until its payment deadline (the latest payment's `expiresAt`, or `createdAt` + `PAYMENT_INTENT_EXPIRES_MIN` when it has no payment) plus a grace period has passed; the worker's checkout-expiry job then moves it to `expired`, expires its pending payments, returns its stock and flash-sale quota, and emits `payment.expired` and `order.canceled` (`reason: "payment_deadline"`, `source: "worker"`; see [webhooks](webhooks.md)). The job runs only when `WORKER_JOBS_ENABLED=true` (see RUNBOOK "Periodic jobs").

### Order Status Flow
```
pending_payment → paid → packed → shipped → out_for_delivery → delivered
      │   │        ↓
      │   └──→ cancelled
      └──────→ expired   (system only: payment deadline + grace passed, or provider expiry)
```

`expired` is terminal (label "Kedaluwarsa"); see payment.md 6.4. The order keeps its stock reserved
until it is paid, cancelled or expired, so `paymentExpiry` + grace (default 10 minutes) is the
latest point at which the customer can still pay.

Status values are returned in **lowercase** (e.g. `pending_payment`, not `PENDING_PAYMENT`).

### Error Cases

| HTTP | Code | Description |
|------|------|-------------|
| 400 | `BAD_REQUEST` | Missing or invalid field (cartId, shippingAddressId, shippingService, paymentMethod) |
| 400 | `BAD_REQUEST` | `paymentMethod` is not in the allowed enum |
| 400 | `SHIPPING_SERVICE_INVALID` | `shippingService` has no courier prefix, or the courier or service is unknown (`details: {shippingService}`) |
| 400 | `BAD_REQUEST` | The shipping address has an empty city |
| 400 | `BAD_REQUEST` | `cartId` or `shippingAddressId` is not a valid UUID |
| 400 | `BAD_REQUEST` | `"cart is empty"`, or `"cart not found"` (unknown, or a cart of another customer or store) |
| 400 | `BAD_REQUEST` | `"shipping address not found"`: it does not exist or belongs to another user |
| 400 | `OUT_OF_STOCK` | A line has more units than there are in stock, or than the flash sale has left (`details: {productId, slug}`); nothing was ordered |
| 400 | `MISSING_TENANT` | The request names no store |
| 401 | `UNAUTHORIZED` | Missing or invalid auth token |
| 403 | `TENANT_FORBIDDEN` | The user is not a member of the store |
| 409 | `PRICE_CHANGED` | A price is higher than the cart showed (`details: {items: [{itemId, productId, variantId, title, from, to}], retryable: true}`). The cart has the new prices: show them, then send the request again. When a bundle saves less than shown, `details.bundles` has `[{bundleId, name, from, to}]`. A lower price is charged without asking |
| 409 | `PRODUCT_UNAVAILABLE` | A cart line's product is no longer published (`details: {productId, slug}`) |
| 409 | `CONFLICT` | The cart kept changing during the checkout, or it lost a row-lock race (deadlock, lock timeout, serialization failure) with another checkout or an admin catalog write; nothing was committed, retry (`details: {retryable: true}`) |
| 409 | `SHIPPING_COST_CHANGED` | `shippingCost` was sent and differs from the server's quote; nothing was ordered. `details: {expected, actual}`: `expected` is the value the client sent, `actual` the server rate. Re-quote and show the new price. Negative values are refused the same way. |
| 409 | `ORDER_TOTAL_NOT_PAYABLE` | The computed total is 0 or less (for example a voucher covering everything); no order is written (`details: {total}`) |
| 400 | `VOUCHER_INVALID` | The cart's voucher does not exist in this store (`details: {voucherCode}`) |
| 409 | `VOUCHER_NOT_APPLICABLE` | The voucher does not apply to the lines being ordered. `details: {voucherCode, reason}` with `reason` `NOT_STARTED`, `EXPIRED`, `MIN_SPEND` (plus `minSpend`) or `NO_ELIGIBLE_ITEMS` |
| 409 | `VOUCHER_USAGE_EXCEEDED` | The voucher's total or per-customer limit is reached. `details: {voucherCode, reason}` with `reason` `USAGE_LIMIT` or `PER_USER_LIMIT` |
| 502 | `SHIPPING_UNAVAILABLE` | The shipping provider failed; retry (`details: {retryable: true}`) |
| 503 | `UNAVAILABLE` | No shipping provider is configured |
| 500 | `INTERNAL` | An unexpected failure; nothing was ordered (`details: {requestId}`). Repeat the request with the same `Idempotency-Key` |

### Voucher

The cart's voucher is evaluated inside the checkout transaction, on the exact lines being ordered and for the signed-in customer. The cart, the draft, the checkout and the admin preview share one rule (`internal/voucher`, `Evaluate`). A voucher that does not apply refuses the order; the discount is never dropped silently. The per-customer limit is `perUserLimit`: not set means `VOUCHER_PER_USER_LIMIT_DEFAULT`, `0` means unlimited.

A use is recorded when the order is paid. With `VOUCHER_RESERVE_AT_CHECKOUT=true` it is reserved when the order is created, under the voucher's row lock, and given back when the order ends unpaid, so limits also hold for orders that wait for payment. Settlement never refuses a paid order because of a voucher limit.

### Checkout draft

`POST /api/v1/checkout/draft` takes the same body and returns the totals the order would get. Shipping is quoted on the server exactly as above, but `shippingCost` is ignored (the draft never answers `SHIPPING_COST_CHANGED`), so it always returns the current rate. `data.shippingOption` is `{id, courier, service, etd, cost, weightGram}`: `id` echoes the request's `shippingService`, `service` is the quoted provider service (e.g. `REG`), `weightGram` is the weight of the cart lines, and `cost` is the server rate (also `data.totals.shipping`). When the cart has a voucher, `data.voucher` is `{code, applied, discount}`, plus `error: {code, reason, minSpend?}` when it does not apply. A total of 0 or less is returned as is; `POST /checkout` then refuses it with `ORDER_TOTAL_NOT_PAYABLE`. Errors: `400 SHIPPING_SERVICE_INVALID`, `400 BAD_REQUEST` (empty address city), `502 SHIPPING_UNAVAILABLE`, `503 UNAVAILABLE`.

### Idempotency-Key

`POST /api/v1/checkout` stores the key on the order, scoped to the tenant and the signed-in customer. Send one new key (a UUID) per checkout attempt.

| Request | Answer |
|------|------|
| First request with a key | `201` and the new order |
| Same key, same request | `200`, header `Idempotent-Replayed: true`, and the order the key created. Looked up before address, shipping, price and stock checks. `status` is the order's current status; an order still waiting for payment carries its payment link |
| Same key, different request | `422 IDEMPOTENCY_KEY_REUSED` |
| Key longer than 200 characters or not printable ASCII | `400 IDEMPOTENCY_KEY_INVALID` |
| No key | Served, logged and counted in `toko_checkout_without_idempotency_key_total`. With `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY=true`: `400 IDEMPOTENCY_KEY_REQUIRED` |

A refused checkout creates nothing, so its key stays unused. Reuse a key only when the outcome is unknown (network failure, timeout, `5xx`). Two checkouts of one cart run one after the other: the second one replays, or finds the cart empty.

`POST /checkout/draft`, `POST /payments/intent` and the cart write routes keep the short-lived key described in the spec (`409 IDEMPOTENT_REPLAY` within `IDEMPOTENCY_TTL_SEC`).

### Cart after checkout

The order takes exactly the ordered lines and the voucher out of the cart, in the same transaction. A line added while the checkout ran stays. A refused checkout leaves the cart unchanged.
