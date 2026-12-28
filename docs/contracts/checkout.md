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
| `cartId` | string (uuid) | Yes | A guest cart, or a cart of the customer |
| `shippingAddressId` | string (uuid) | Yes | ID of the user's saved shipping address. Must belong to the authenticated user. |
| `shippingService` | string | Yes | Shipping service id `<courier>-<service>` (e.g. `jne-reg`), built from the shipping quote (`courier` + `service`). |
| `shippingCost` | integer | No | The cost in IDR the shopper was shown. It is never charged. If it differs from the server's rate, the answer is `409 SHIPPING_COST_CHANGED`. Omit it to accept the server's rate. |
| `paymentMethod` | string (enum) | Yes | One of the payment methods listed below. |
| `notes` | string | No | Notes for the order, up to 500 characters; more is `400 VALIDATION_ERROR` |
| `expectedTotal` | integer | No, but recommended | The total the shopper agreed to (`totals.total` of the draft). A higher total is refused with `409 PRICE_CHANGED`. Without it, only the prices of lines and bundles are compared, not a voucher that was changed meanwhile |

**Shipping.** The server asks for the rate again, with the city of the address and the weight of the cart lines, as
[the shipping quote of the cart](cart.md#38-get-shipping-quote) does, and charges it. It never falls back to the
value of the client.

**Response:** `201 Created`
```json
{
  "data": {
    "orderId": "order-uuid",
    "orderNumber": "ORD-20251207-001",
    "status": "pending_payment",
    "total": 21327000,
    "currency": "IDR",
    "paymentMethod": "bank_transfer",
    "paymentUrl": "https://payment.gateway.com/pay/xxx",
    "paymentExpiry": "2025-12-07T10:15:00Z",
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
| `currency` | string | Currency of the server (`CURRENCY_CODE`), `IDR` by default |
| `paymentMethod` | string | Echo of the request `paymentMethod` |
| `paymentUrl` | string | Payment page of the provider. Empty when the payment could not be started (see below). |
| `paymentExpiry` | string (date-time) \| null | When the payment page expires. `null` when the payment could not be started. |
| `createdAt` | string (date-time) | Order creation timestamp |

### Order Number Format

`orderNumber` follows the pattern `ORD-YYYYMMDD-NNN`:
- `YYYYMMDD`: the UTC date of order creation
- `NNN`: a sequence number of at least three digits, incremented per order within the same UTC day and starting at `10000`. Numbers are unique but may have gaps: a checkout that fails late uses up its number. Older orders have numbers from `001`

Example: the first order on 2027-01-07 is `ORD-20270107-10000`, the second is `ORD-20270107-10001`.

### Payment Methods

- `bank_transfer` - Bank Transfer
- `virtual_account` - Virtual Account
- `credit_card` - Credit Card
- `ewallet_gopay` - GoPay
- `ewallet_ovo` - OVO
- `ewallet_dana` - DANA

Any other value is `400 BAD_REQUEST`.

### Payment Provider Behavior

The checkout asks the configured provider (Midtrans or Xendit) for a payment page. It expires after 15 minutes
(`PAYMENT_INTENT_EXPIRES_MIN`), for every payment method.

When the provider fails or is not configured, the order is created all the same: the answer is `201`, `paymentUrl` is
empty and `paymentExpiry` is `null`. The customer can start the payment with
[`POST /payments/intent`](payment.md#61-create-or-reuse-payment-intent) until the order expires.

### Expired orders and `order.canceled`

An unpaid order keeps its stock reserved until its payment deadline (the latest payment's `expiresAt`, or `createdAt` + `PAYMENT_INTENT_EXPIRES_MIN` when it has no payment) plus a grace period has passed; the worker's checkout-expiry job then moves it to `expired`, expires its pending payments, returns its stock and flash-sale quota, and emits `payment.expired` and `order.canceled` (`reason: "payment_deadline"`, `source: "worker"`; see [webhooks](webhooks.md)). The job runs only when `WORKER_JOBS_ENABLED=true` ([payment.md 6.4](payment.md#64-order-expiry-worker)).

### Order Status Flow
```
pending_payment → paid → packed → shipped → out_for_delivery → delivered
      │   │        ↓
      │   └──→ cancelled   (from paid: staff only; from packed: staff, once the money went back)
      └──────→ expired   (system only: payment deadline + grace passed, or provider expiry)
```

`expired` is final. The order keeps its stock reserved
until it is paid, cancelled or expired, so `paymentExpiry` + grace (default 10 minutes) is the
latest point at which the customer can still pay.

Status values are returned in **lowercase** (e.g. `pending_payment`, not `PENDING_PAYMENT`).

### Errors

Nothing is ordered after an error, and the cart keeps its lines. The checks run in this order: the fields of the request, the
`Idempotency-Key` (a repeated request is answered here), address and cart, prices, shipping, the number of the
customer's orders, products, voucher, total, stock.

| HTTP | Code | Meaning |
|------|------|-------------|
| 400 | `BAD_REQUEST` | A field is missing or invalid, the cart is empty, the address has no city, or a cart line has no variant (`details: {productId, slug}`) |
| 400 | `BAD_REQUEST` | `"cart not found"` or `"shipping address not found"`: also one of another customer |
| 400 | `VALIDATION_ERROR` | `notes` is too long (`details.field`) |
| 400 | `SHIPPING_SERVICE_INVALID` | `shippingService` has no courier prefix, or the courier or service is unknown (`details: {shippingService}`) |
| 400 | `VOUCHER_INVALID` | The cart's voucher does not exist in this store (`details: {voucherCode}`) |
| 400 | `OUT_OF_STOCK` | A line has more units than there are in stock, or than the flash sale has left (`details: {productId, slug}`) |
| 400 | `IDEMPOTENCY_KEY_INVALID`, `IDEMPOTENCY_KEY_REQUIRED` | See [Idempotency-Key](#idempotency-key) |
| 400 | `MISSING_TENANT` | The request names no store |
| 401 | `UNAUTHORIZED` | Missing or invalid token |
| 403 | `TENANT_FORBIDDEN` | The user is not a member of the store |
| 409 | `PRICE_CHANGED` | A price is higher than the cart showed (`details: {items: [{itemId, productId, variantId, title, from, to}], retryable: true}`). Read the cart or the draft again and show the new prices; until then the request is refused again. When a bundle saves less than shown, `details.bundles` has `[{bundleId, name, from, to}]`. When the request has `expectedTotal` and the order would cost more, `items` can be empty and `details.total` has the new total. A lower price is charged without asking |
| 409 | `SHIPPING_COST_CHANGED` | `shippingCost` was sent and differs from the server's rate. `details: {expected, actual}`: `expected` is the value the client sent. Show the new price |
| 409 | `PRODUCT_UNAVAILABLE` | A cart line's product is no longer published (`details: {productId, slug}`) |
| 409 | `VOUCHER_NOT_APPLICABLE` | The voucher does not apply to these lines. `details: {voucherCode, reason}` with `reason` `NOT_STARTED`, `EXPIRED`, `MIN_SPEND` (plus `minSpend`) or `NO_ELIGIBLE_ITEMS` |
| 409 | `VOUCHER_USAGE_EXCEEDED` | The voucher's total or per-customer limit is reached. `details: {voucherCode, reason}` with `reason` `USAGE_LIMIT` or `PER_USER_LIMIT` |
| 409 | `TOO_MANY_ORDERS` | The customer made 20 orders in 24 hours, cancelled ones included (`CHECKOUT_MAX_ORDERS_PER_DAY`, `details: {orders}`). The message can be shown |
| 409 | `CART_FULL` | A cart from before has more than 100 lines (`details: {maxLines}`) |
| 409 | `TOO_MANY_UNPAID_ORDERS` | The customer already has 5 unpaid orders (`CHECKOUT_MAX_UNPAID_ORDERS`, `details: {unpaid}`); each holds stock. The message can be shown |
| 429 | `RATE_LIMIT_EXCEEDED` | More than 30 quotes, drafts and checkouts of one customer in a minute, or 200 in a day that the courier service has to answer. Or, from one address over all its accounts in a day: 400 orders, or 600 quotes that the courier service has to answer |
| 409 | `ORDER_TOTAL_NOT_PAYABLE` | The total is 0 or less, for example because a voucher covers everything (`details: {total}`) |
| 409 | `CONFLICT` | The cart kept changing, or another request held the same rows for too long. Send the request again (`details: {retryable: true}`) |
| 422 | `IDEMPOTENCY_KEY_REUSED` | See [Idempotency-Key](#idempotency-key) |
| 500 | `INTERNAL` | An unexpected failure (`details: {requestId}`). Repeat the request with the same `Idempotency-Key` |
| 502 | `SHIPPING_UNAVAILABLE` | The shipping provider failed. Send the request again while `details.retryable` is `true`; `false` means that the courier does not take the parcel to the city: no service there, or too heavy |
| 503 | `UNAVAILABLE` | No shipping provider is configured |

### Voucher

The cart's voucher is evaluated inside the checkout transaction, on the exact lines being ordered and for the signed-in customer. The cart, the draft, the checkout and the admin preview use the same rule. A voucher that does not apply refuses the order; the discount is never dropped silently. The per-customer limit is `perUserLimit`: not set means `VOUCHER_PER_USER_LIMIT_DEFAULT`, `0` means unlimited.

A use is recorded when the order is paid. With `VOUCHER_RESERVE_AT_CHECKOUT=true` it is reserved when the order is created, under the voucher's row lock, and given back when the order ends unpaid, so limits also hold for orders that wait for payment. Settlement never refuses a paid order because of a voucher limit.

### Checkout draft

`POST /api/v1/checkout/draft` takes the same body and answers `201` with the totals the order would get
(`CheckoutDraft` in the spec). It creates nothing, but it gives the cart its current prices, so the checkout does
not answer `PRICE_CHANGED` for them. `priceChanges` lists the lines that got another price, as in the
[cart](cart.md#32-get-cart); they are listed once, by whichever of the two is read first.

- `paymentMethod` may be left out.
- `shippingCost` is ignored: the draft always has the current rate, in `shippingOption.cost` and `totals.shipping`.
- `shippingOption.service` is the provider's name of the service (`REG`), `id` the one of the request (`jne-reg`).
- `voucher` is present when the cart has one: `{code, applied, discount}`, plus `error: {code, reason, minSpend?}` when
  it does not apply.
- A total of 0 or less is returned as it is; the checkout then refuses it.
- The draft does not check the stock or whether the products are still for sale.

Errors: `400 BAD_REQUEST`, `400 SHIPPING_SERVICE_INVALID`, `409 CART_FULL`, `409 CONFLICT`, `429 RATE_LIMIT_EXCEEDED`, `502
SHIPPING_UNAVAILABLE` and `503 UNAVAILABLE` as above, and
`409 IDEMPOTENT_REPLAY` for its short-lived [`Idempotency-Key`](README.md#idempotency-key).

### Idempotency-Key

`POST /api/v1/checkout` stores the key on the order, scoped to the tenant and the signed-in customer. Send one new key (a UUID) per checkout attempt.

| Request | Answer |
|------|------|
| First request with a key | `201` and the new order |
| Same key, same request | `200`, header `Idempotent-Replayed: true`, and the order the key created. `status` is the order's current status; an order still waiting for payment carries its payment link |
| Same key, different request | `422 IDEMPOTENCY_KEY_REUSED` |
| Key longer than 200 characters or not printable ASCII | `400 IDEMPOTENCY_KEY_INVALID` |
| No key | Served, logged and counted in `toko_checkout_without_idempotency_key_total`. With `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY=true`: `400 IDEMPOTENCY_KEY_REQUIRED` |

A refused checkout creates nothing, so its key stays unused. Reuse a key only when the outcome is unknown (network failure, timeout, `5xx`). Two checkouts of one cart run one after the other: the second one replays, or finds the cart empty.

### Cart after checkout

The order takes exactly the ordered lines and the voucher out of the cart, in the same transaction. A line added while the checkout ran stays. A refused checkout leaves the cart unchanged.
