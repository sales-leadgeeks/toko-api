# Admin Endpoints

> **Last Updated:** 2026-12-27

All admin endpoints need a bearer token, the store in `X-Tenant-ID`, an ACTIVE membership in that store with a **staff
role**, and the **permission** of the endpoint ([list](#permissions-per-endpoint),
[roles](auth.md#112-roles--permissions)). Without the permission the answer is `403 FORBIDDEN`, and
`details.required` names it:

```json
{ "error": { "code": "FORBIDDEN", "message": "insufficient permissions", "details": { "required": "orders:write" } } }
```

`details.required` is `"staff"` for a member whose role is `customer`, and `"platform-admin"` for the endpoints that
belong to the whole server. A resource of another store is `404`, never `403`, and a product or category cannot
refer to a brand or category of another store (`400`).

Voucher codes, product slugs, category slugs, brand names and slugs, and variant SKUs are unique in one store. A
`409 CONFLICT` always means that this store already uses the value.

Every request of an active member to `/api/v1/admin/*` is written to the audit log with its route, user and
status, also when it is refused with `403 FORBIDDEN`. Requests with `401 UNAUTHORIZED` or `403 TENANT_FORBIDDEN` are not. Reads can be sampled
(`AUDIT_SAMPLING_RATE`), changes never are.

All error tables below leave out the errors of every endpoint ([README](README.md#common-error-codes)).

Dashboard overview, order stats and the reports (`/api/v1/admin/analytics/overview`, `/api/v1/admin/orders/stats`, `/api/v1/admin/reports/*`, including CSV export and the revenue rule) are documented in [Analytics](analytics.md).

## 6.1 List Flash Sale Campaigns

```http
GET /api/v1/admin/flash-sales?page=1&limit=20
Authorization: Bearer <admin_token>
```

Returns a paginated list of flash sale campaigns with their items.

**Query parameters:**

- `page`: page number (default: 1)
- `limit`: page size, capped at `100` (default: 20)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "campaign-uuid",
      "name": "Summer Flash Sale",
      "slug": "summer-flash-sale",
      "status": "ACTIVE",
      "phase": "live",
      "startsAt": "2025-12-01T00:00:00Z",
      "endsAt": "2025-12-05T23:59:59Z",
      "createdAt": "2025-12-01T00:00:00Z",
      "updatedAt": "2025-12-01T00:00:00Z",
      "items": [
        {
          "id": "item-uuid",
          "productId": "product-uuid",
          "title": "MacBook Pro 14 M3",
          "slug": "macbook-pro-14-m3",
          "originalPrice": 25000000,
          "salePrice": 20000000,
          "discountBps": 2000,
          "stock": 10,
          "stockLimit": 10,
          "soldCount": 0,
          "thumbnail": "https://cdn.toko.com/products/mbp14.jpg"
        }
      ]
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 3
  }
}
```

**Campaign status values:**

- `DRAFT`: not visible to customers
- `SCHEDULED`, `ACTIVE`: published. The times decide: the sale runs from `startsAt` to `endsAt` with either status
- `ENDED`: ended by staff

`phase` tells where the campaign stands now: `draft`, `upcoming`, `live` or `ended`.

**Item fields:**

- `stock`: remaining available stock (stockLimit - soldCount, or total variant stock if no limit)
- `stockLimit`: optional per-campaign stock cap (nullable)
- `soldCount`: number of units sold in this campaign
- `discountBps`: discount in basis points (e.g., 2000 = 20%)

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.2 Get Flash Sale Campaign

```http
GET /api/v1/admin/flash-sales/{id}
Authorization: Bearer <admin_token>
```

Returns a single flash sale campaign with all its items.

**Path parameter:**

- `id`: campaign UUID

**Response:** `200 OK`

```json
{
  "data": {
    "id": "campaign-uuid",
    "name": "Summer Flash Sale",
    "slug": "summer-flash-sale",
    "status": "ACTIVE",
    "phase": "live",
    "startsAt": "2025-12-01T00:00:00Z",
    "endsAt": "2025-12-05T23:59:59Z",
    "createdAt": "2025-12-01T00:00:00Z",
    "updatedAt": "2025-12-01T00:00:00Z",
    "items": [
      {
        "id": "item-uuid",
        "productId": "product-uuid",
        "title": "MacBook Pro 14 M3",
        "slug": "macbook-pro-14-m3",
        "originalPrice": 25000000,
        "salePrice": 20000000,
        "discountBps": 2000,
        "stock": 10,
        "stockLimit": 10,
        "soldCount": 0,
        "thumbnail": "https://cdn.toko.com/products/mbp14.jpg"
      }
    ]
  }
}
```

**Response:** `404 Not Found` if campaign doesn't exist.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `NOT_FOUND`, `INTERNAL`.

---

## 6.3 Create Flash Sale Campaign

```http
POST /api/v1/admin/flash-sales
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Creates a new flash sale campaign with product items.

**Request:**

```json
{
  "name": "Summer Flash Sale",
  "slug": "summer-flash-sale",
  "startsAt": "2025-12-01T00:00:00Z",
  "endsAt": "2025-12-05T23:59:59Z",
  "items": [
    {
      "productId": "product-uuid",
      "salePrice": 20000000,
      "stockLimit": 10
    }
  ]
}
```

- `name`: required, campaign name
- `slug`: required, unique in the store
- `status`: optional, `DRAFT` by default
- `startsAt` / `endsAt`: required, RFC 3339 with a timezone
- `items`: required array of product items
  - `productId`: required, product UUID
  - `salePrice`: required, sale price in IDR
  - `stockLimit`: optional, per-campaign stock cap, integer >= 1; `null` or absent means unlimited (product variant stock applies). `0` is rejected with `400`.

**Response:** `201 Created`

```json
{ "data": { "id": "campaign-uuid" } }
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `CONFLICT` (duplicate slug), `INTERNAL`.

---

## 6.4 Update Flash Sale Campaign

```http
PATCH /api/v1/admin/flash-sales/{id}
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Updates a flash sale campaign. All fields are optional (absent = unchanged, at least one is required), so `{ "status": "ENDED" }` is enough to end it. The update is applied in a single transaction, scoped to the caller's tenant.

**Request:**

```json
{
  "name": "Updated Summer Sale",
  "slug": "updated-summer-sale",
  "status": "ACTIVE",
  "startsAt": "2025-12-01T00:00:00Z",
  "endsAt": "2025-12-10T23:59:59+07:00",
  "items": [
    {
      "id": "existing-item-uuid",
      "productId": "product-uuid",
      "salePrice": 19000000,
      "stockLimit": 15
    },
    { "productId": "new-product-uuid", "salePrice": 9000000, "stockLimit": null }
  ]
}
```

Rules:

- `name`, `slug`: optional, non-empty when present.
- `status`: optional, one of `DRAFT`, `SCHEDULED`, `ACTIVE`, `ENDED` (any transition is allowed; an empty string is rejected). `SCHEDULED` and `ACTIVE` require the resulting `endsAt` to be in the future. `ENDED` campaigns can still be edited and rescheduled.
- `startsAt`, `endsAt`: optional, **RFC 3339 with a timezone** (e.g. `2025-12-01T00:00:00Z`, `2025-12-10T23:59:59+07:00`). Values without a timezone (e.g. `2025-12-01T00:00`) are rejected with `400`. The resulting `endsAt` must be after `startsAt`.
- `items`: optional; when present it is a **full replacement** keyed by item `id`:
  - an entry with `id` updates that existing item (the `id` must belong to this campaign);
  - an entry without `id` adds a new item;
  - existing items missing from the list are removed.
  - At least one item is required (`items: []` is rejected). `productId` values must be unique within the request and must belong to the caller's tenant.
- `salePrice`: integer >= 0 and **lower than the product's current price**.
- `stockLimit`: `null` = unlimited; for an entry with `id`, an absent key keeps the item's current limit; for a new entry absent = unlimited. An integer must be >= 1 and >= the item's `soldCount`; `0` is rejected with `400`.
- Items with sales (`soldCount > 0`) cannot be removed (`409`) or re-pointed to another product (`400`). Their `salePrice` can change, which affects future carts only.
- Products cannot be swapped between two existing items in one request (`400`); remove one item and add it again. Moving an item to a product freed by another item in the same request is allowed.
- Removing an item without sales also discards its released reservation history (`RELEASED` rows of abandoned checkouts). Items with active (`RESERVED`) or committed reservations cannot be removed.
- Editing items of an active campaign affects carts that hold a removed or changed product: checkout reports that the flash sale is no longer active for that line.

**Response:** `200 OK` with the full campaign (same shape as `GET /api/v1/admin/flash-sales/{id}`); `items` is `[]` when the campaign has none.

```json
{
  "data": {
    "id": "campaign-uuid",
    "name": "Updated Summer Sale",
    "slug": "updated-summer-sale",
    "status": "ACTIVE",
    "phase": "upcoming",
    "startsAt": "2025-12-01T00:00:00Z",
    "endsAt": "2025-12-10T16:59:59Z",
    "createdAt": "2025-11-01T08:00:00Z",
    "updatedAt": "2025-11-20T10:00:00Z",
    "items": [
      {
        "id": "item-uuid",
        "productId": "product-uuid",
        "title": "Product title",
        "slug": "product-slug",
        "originalPrice": 25000000,
        "salePrice": 19000000,
        "discountBps": 2400,
        "stock": 15,
        "stockLimit": 15,
        "soldCount": 0,
        "thumbnail": "https://..."
      }
    ]
  }
}
```

**Errors:**

- `400 BAD_REQUEST`: invalid payload, non-RFC 3339 timestamps, no updatable fields, invalid status, bad date range, empty `items`, duplicate `productId`/`id`, unknown item `id`, product not found in this tenant, `salePrice` not lower than the product price, `stockLimit` below 1 or `soldCount`, product change on an item with sales, product swap.
- `404 NOT_FOUND`: campaign does not exist for this tenant.
- `409 CONFLICT`: slug already used in this tenant; product already in this campaign; removing an item that has sales or active reservations (`details.itemId`); campaign busy (lock timeout or deadlock), retry.
- Also `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.5 Create Voucher

```http
POST /api/v1/admin/vouchers
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Creates a new voucher rule.

**Request:**

```json
{
  "code": "DISC20",
  "kind": "percent",
  "value": 0,
  "percentBps": 2000,
  "minSpend": 100000,
  "usageLimit": 100,
  "perUserLimit": 1,
  "validFrom": "2025-12-01T00:00:00Z",
  "validTo": "2025-12-31T23:59:59Z",
  "productIds": ["product-uuid"],
  "categoryIds": ["category-uuid"],
  "brandIds": ["brand-uuid"],
  "combinable": false,
  "priority": 10
}
```

- `code`: required, unique in the store. Capital and small letters are different; use capitals only (see 6.47)
- `kind`: `fixed_amount` (default) or `percent`
- `value`: discount value in IDR; must be above `0` when `kind` is `fixed_amount`, unused for `percent`
- `percentBps`: basis points (e.g. `2000` = 20%); must be from `1` to `10000` when `kind` is `percent`
- `minSpend`: minimum cart total to apply the voucher
- `usageLimit`: how often it can be used in all (optional; no limit without it)
- `perUserLimit`: how often one customer can use it (optional; `VOUCHER_PER_USER_LIMIT_DEFAULT` (1) without it, `0` means no limit)
- `validFrom` / `validTo`: RFC 3339 (optional)
- `productIds`, `categoryIds`, `brandIds`: restriction lists (optional)
- `combinable`: stored, but without effect: a cart has one voucher
- `priority`: order in `GET /vouchers` (optional, `VOUCHER_DEFAULT_PRIORITY` (100) without it)

**Response:** `201 Created`

```json
{
  "data": {
    "id": "voucher-uuid",
    "code": "DISC20",
    "kind": "percent",
    "value": 0,
    "percent_bps": 2000,
    "min_spend": 100000,
    "usage_limit": 100,
    "used_count": 0,
    "per_user_limit": 1,
    "valid_from": "2025-12-01T00:00:00Z",
    "valid_to": "2025-12-31T23:59:59Z",
    "product_ids": ["product-uuid"],
    "category_ids": ["category-uuid"],
    "brand_ids": ["brand-uuid"],
    "combinable": false,
    "priority": 10,
    "created_at": "2025-12-01T00:00:00Z",
    "updated_at": "2025-12-01T00:00:00Z",
    "tenant_id": "tenant-uuid"
  }
}
```

An unusable discount returns `400 VALIDATION_ERROR` and names the field to correct:

```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "percentBps must be from 1 to 10000 for a percent voucher",
    "details": { "field": "percentBps" }
  }
}
```

`details.field` is `percentBps` for a `percent` voucher and `value` for a `fixed_amount` one. Other
invalid input (malformed body, missing `code`, unknown `kind`, invalid ids) returns `400 BAD_REQUEST`.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `VALIDATION_ERROR`, `CONFLICT` (this tenant already has a voucher with this code; codes are unique per tenant, so another tenant's codes never conflict), `INTERNAL`.

---

## 6.6 Update Voucher

```http
PUT /api/v1/admin/vouchers/{code}
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Replaces the voucher identified by its `code`. The request body uses the same shape as creation: a field that is left out gets the same default as on create, except `productIds`, `categoryIds` and `brandIds`, which stay (an empty list removes the restriction), and the discount is validated as in 6.5 (`400 VALIDATION_ERROR` with `details.field`). The body needs a `code` too, but the one in the path counts; it cannot be changed.

**Response:** `200 OK`

```json
{
  "data": { ...voucher object... }
}
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `VALIDATION_ERROR`, `NOT_FOUND`, `INTERNAL`.

---

## 6.7 Preview Voucher

```http
POST /api/v1/admin/vouchers/preview
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Dry-run evaluation of a voucher for a given cart context without persisting state.

**Request:**

```json
{
  "code": "DISC20",
  "cartTotal": 250000,
  "userId": "user-uuid",
  "items": [
    {
      "productId": "product-uuid",
      "categoryId": "category-uuid",
      "brandId": "brand-uuid",
      "subtotal": 250000
    }
  ]
}
```

- `code`: required
- `cartTotal`: required, cart total in IDR
- `userId`: optional, used for per-user limit checks
- `items`: required, at least one valid item with `subtotal > 0`

**Response:** `200 OK`

```json
{
  "data": {
    "discount": 50000,
    "eligible_amount": 250000,
    "code": "DISC20"
  }
}
```

`400 NOT_ELIGIBLE` when the voucher does not apply (`message` says why), `404 NOT_FOUND` for an unknown code.

---

## 6.8 Update Order Status

```http
PATCH /api/v1/admin/orders/{id}/status
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Advances the order status using state-machine validation. The `{id}` path parameter is the order UUID.

**Request:**

```json
{
  "status": "PACKED"
}
```

**Valid target statuses:**

- `PACKED`
- `SHIPPED`
- `OUT_FOR_DELIVERY`
- `DELIVERED`
- `CANCELLED`

**Typical transitions:**

- `PENDING_PAYMENT` → `CANCELLED` (to mark a pending order paid, use 6.8a, which also settles stock)
- `PAID` → `PACKED`, `CANCELLED`
- `PACKED` → `SHIPPED`, and `CANCELLED` once the payment was refunded in full or taken back by the provider
- `SHIPPED` → `OUT_FOR_DELIVERY`
- `OUT_FOR_DELIVERY` → `DELIVERED`

The backend rejects transitions to an equal or previous state in the status rank.

The order must belong to the admin's tenant; an order of another tenant is reported as `404 NOT_FOUND` and nothing is written.

**Cancellation:**

- `PENDING_PAYMENT` → `CANCELLED` runs in one transaction under the order row lock (lock order: order, payments, reservations): `PENDING` payments become `EXPIRED`, still-`RESERVED` inventory reservations become `RELEASED` and their stock is returned, the flash-sale quota is released, and the order is cancelled. If the order left `PENDING_PAYMENT` before its row was locked (paid or expired concurrently), nothing is written and the response is `409 ORDER_STATUS_CHANGED`.
- `PAID` → `CANCELLED` runs in one transaction with the same locks: the order is cancelled, its `COMMITTED` reservations become `RELEASED` and their stock is returned, its flash-sale quota is released, and intents that are still `PENDING` become `EXPIRED`. If the order left `PAID` before its row was locked (packed or cancelled concurrently), nothing is written and the response is `409 ORDER_STATUS_CHANGED`. Stock and quota are returned exactly once.
- Cancelling a paid order **never calls the payment provider**. The captured payment stays `PAID` and appears in [6.35](#635-payments-needing-refund) with the amount still to be refunded, and `toko_payment_refund_needed_total{provider,reason="order_cancelled"}` is incremented (alert `PaymentRefundNeeded`). Refund the customer at the provider, then record it with [6.36](#636-mark-payment-refunded). A payment that was already fully refunded is not listed. The voucher usage of a paid order is kept.
- Both emit the `order.canceled` event after the change is committed, with payload `{orderId, tenantId, status: "CANCELLED", userId?, email?, source: "admin"}`.

`EXPIRED` is a system-only terminal status (set by the worker when the payment deadline passed, or
by a provider-reported expiry). It is not a valid target here and nothing transitions out of it
(`400 BAD_REQUEST` for the target, `409 INVALID_STATE` from it). Admin order objects return
`"status": "EXPIRED"`; `GET /api/v1/admin/orders?status=EXPIRED` filters on it. An `EXPIRED` order
whose `paymentStatus` is `PAID` received a late payment and needs a manual refund (RUNBOOK
"Late payments").

**Response:** `204 No Content`

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `MISSING_TENANT`, `NOT_FOUND` (unknown order or another tenant's order), `INVALID_STATE` (transition not allowed), `ORDER_STATUS_CHANGED` (409, the order's status changed during cancellation; reload and retry), `ORDER_REFUNDED` and `PAYMENT_REVERSED` (409, an order that was refunded in full, or whose payment the provider took back, cannot be packed or shipped; cancel it. `PACKED` can become `CANCELLED` only then), `REFUND_IN_PROGRESS` (409, a refund of the order is not finished, so it is not packed or shipped yet), `INTERNAL`.

---

## 6.37 Payment Proofs

| Endpoint | Answer |
|---|---|
| `GET /api/v1/admin/orders/{id}/payment-proofs` | `{"data": [{"id", "filename", "contentType", "size", "createdAt"}]}`, oldest first |
| `GET /api/v1/admin/orders/{id}/payment-proofs/{proofId}` | the file, as an attachment |

Permission `orders:read`. The files need the bearer token, so load them with `fetch`
and show a blob URL; an `<img src>` to the API does not work. An order or proof of
another store answers `404 NOT_FOUND`.

---

## 6.8a Confirm Manual Payment

```http
POST /api/v1/admin/orders/{id}/confirm-payment
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Marks a `PENDING_PAYMENT` order as paid after an admin has verified a manual bank transfer
(usually from the customer's uploaded payment proof). It settles the order exactly like a provider
`PAID` callback, under the order row lock: a payment of the provider `manual` is recorded as `PAID` and
the open payment links of the order are closed. With `"method": "gateway"` the provider's own payment
becomes `PAID` instead, for money the provider has although its callback is missing. When one of the
order's payments is already `PAID`, that one is used and no second capture is recorded. There is a `payment_events` row
`{source: "admin", reason: "manual_confirmation", actorId, note}`, the order moves
`PENDING_PAYMENT` → `PAID` through the status guard, reservations and flash-sale quota are
committed, the voucher is settled and `order.paid` is emitted (customer email, in-app
`order_paid`, outbound webhooks). Permission `refunds:write` (owner, admin, manager): settling a
payment is a money operation, so `orders:write` (fulfillment) is not enough; the call is
audit-logged like other admin routes. Only orders of the caller's tenant can be confirmed.

**Request** (body optional):

```json
{ "note": "BCA transfer verified, ref 123456" }
```

- `note`: optional, at most 500 characters, stored on the payment event.
- `method`: optional, `transfer` (default) or `gateway`. It decides how a refund goes: money that came by transfer is
  returned by hand and recorded with `method: "manual"`, the rest goes through the provider.
- `paymentId`: with `gateway`, the payment that was paid. Required when the order has several at the provider: without it
  the answer is `409 PAYMENT_AMBIGUOUS` with `details.payments` (`paymentId`, `provider`, `reference`, `status`,
  `createdAt`).

**Response:** `200 OK`

```json
{
  "data": {
    "orderId": "order-uuid",
    "orderStatus": "PAID",
    "paymentId": "payment-uuid",
    "paymentStatus": "PAID"
  }
}
```

**Errors:**

- `400 BAD_REQUEST`: invalid order id or malformed JSON; `400 VALIDATION_ERROR`: note too long or an unknown `method`;
  `400 TENANT_REQUIRED`: no tenant resolved.
- `404 NOT_FOUND`: order does not exist or belongs to another tenant.
- `409 INVALID_STATE`: the order is not `PENDING_PAYMENT` (e.g. already `PAID`, `CANCELLED` or
  `EXPIRED`; expired orders have had their stock released and cannot be revived), the latest
  payment was refunded, or a payment of the order was partially refunded.
- `401 UNAUTHORIZED`, `403 FORBIDDEN`, `500 INTERNAL`.

---

## 6.9 Create Shipment

```http
POST /api/v1/admin/orders/{id}/shipment
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Registers the parcel of an order that is `PAID` or `PACKED`, and moves a paid order to `PACKED` in the same transaction.
Both fields are optional.

**Request:**

```json
{
  "courier": "jne",
  "trackingNumber": "JP1234567890"
}
```

**Response:** `201 Created`

```json
{
  "data": {
    "id": "shipment-uuid",
    "orderId": "order-uuid",
    "status": "PENDING",
    "courier": "jne",
    "trackingNumber": "JP1234567890",
    "lastStatus": "PENDING",
    "lastEventAt": "2026-03-01T03:00:00Z",
    "events": []
  }
}
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `NOT_FOUND`, `INVALID_STATE` (order not eligible), `ALREADY_EXISTS`, `ORDER_REFUNDED` and `PAYMENT_REVERSED` (refunded in full, or the provider took the payment back: cancel it instead), `REFUND_IN_PROGRESS` (a refund of the order is not finished), `INTERNAL`.

---

## 6.10 Create Webhook Endpoint

```http
POST /api/v1/admin/webhooks
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Registers a new webhook endpoint for the request's tenant. `tenant_id` is set
from the resolved tenant (never from the body), so the endpoint receives exactly
that tenant's domain events (see [Webhooks](webhooks.md)).

**Request:**

```json
{
  "name": "Inventory sync",
  "url": "https://partner.example.com/webhooks",
  "secret": "webhook-secret",
  "active": true,
  "topics": ["order.paid", "shipment.shipped"]
}
```

- `name`, `url`, `secret`: required
- `active`: optional, defaults to `true`
- `url`: https; http only for localhost
- `topics`: optional array of [topics](webhooks.md#outbound-webhooks-domain-events); the server does not check their names. Empty means all topics (except `alert.back_in_stock` / `alert.price_drop`, which are never delivered to webhooks; see [Product Alerts](alerts.md))

**Response:** `201 Created`

Note: the backend returns the endpoint object directly, not wrapped in `{ "data": ... }`.

```json
{
  "id": "endpoint-uuid",
  "name": "Inventory sync",
  "url": "https://partner.example.com/webhooks",
  "secret": "webhook-secret",
  "active": true,
  "topics": ["order.paid", "shipment.shipped"],
  "created_at": "2025-12-01T00:00:00Z",
  "updated_at": "2025-12-01T00:00:00Z",
  "tenant_id": "tenant-uuid"
}
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `INTERNAL`.

---

## 6.11 Update Webhook Endpoint

```http
PUT /api/v1/admin/webhooks/{id}
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Updates the request tenant's webhook endpoint identified by `{id}`. An endpoint
of another tenant is `404 NOT_FOUND` and stays unchanged.

**Request:** same shape as creation.

**Response:** `200 OK`

Note: the backend returns the endpoint object directly, not wrapped in `{ "data": ... }`.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `NOT_FOUND`, `INTERNAL`.

---

## 6.12 List Webhook Endpoints

```http
GET /api/v1/admin/webhooks?limit=50&offset=0
Authorization: Bearer <admin_token>
```

Returns the request tenant's webhook endpoints (never another tenant's).

**Query parameters:**

- `limit`: page size, capped at `200` (default `50`)
- `offset`: items to skip (default `0`)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "endpoint-uuid",
      "name": "Inventory sync",
      "url": "https://partner.example.com/webhooks",
      "secret": "webhook-secret",
      "active": true,
      "topics": ["order.paid"],
      "created_at": "2025-12-01T00:00:00Z",
      "updated_at": "2025-12-01T00:00:00Z",
      "tenant_id": "tenant-uuid"
    }
  ]
}
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.13 Delete Webhook Endpoint

```http
DELETE /api/v1/admin/webhooks/{id}
Authorization: Bearer <admin_token>
```

Removes the request tenant's webhook endpoint identified by `{id}`. An unknown
id or an endpoint of another tenant is `404 NOT_FOUND` and nothing is deleted.

**Response:** `204 No Content`

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `NOT_FOUND`, `INTERNAL`.

---

## 6.14 List Webhook Deliveries

```http
GET /api/v1/admin/webhook-deliveries?endpointId=&eventId=&status=&limit=50&offset=0
Authorization: Bearer <admin_token>
```

The deliveries of all stores.

**Query parameters:**

- `endpointId`, `eventId`: optional filters; a value that is not a UUID is ignored
- `status`: optional: `PENDING`, `DELIVERING`, `DELIVERED`, `FAILED` or `DLQ`
- `limit`: page size, capped at `200` (default `50`)
- `offset`: items to skip (default `0`)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "delivery-uuid",
      "endpoint_id": "endpoint-uuid",
      "event_id": "event-uuid",
      "status": "PENDING",
      "attempt": 1,
      "max_attempt": 3,
      "next_attempt_at": "2025-12-01T00:05:00Z",
      "last_error": null,
      "response_status": null,
      "response_body": null,
      "created_at": "2025-12-01T00:00:00Z",
      "updated_at": "2025-12-01T00:00:00Z",
      "tenant_id": "tenant-uuid",
      "endpoint_name": "ERP",
      "endpoint_url": "https://erp.example.com/hooks",
      "endpoint_active": true
    }
  ],
  "total": 42
}
```

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.15 Replay Webhook Delivery

```http
POST /api/v1/admin/webhook-deliveries/{id}/replay
Authorization: Bearer <admin_token>
```

Resets the delivery and queues it now. `503 QUEUE_UNAVAILABLE`: it was reset but could not be queued; send the
request again.

**Response:** `200 OK`

Note: the backend returns the delivery object directly, not wrapped in `{ "data": ... }`.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `NOT_FOUND`, `INTERNAL`.

---

## 6.16 List Dead-Letter Queue (DLQ) Items

```http
GET /api/v1/admin/queue/dlq?kind=webhook-delivery&limit=50&offset=0
Authorization: Bearer <admin_token>
```

Returns DLQ entries filtered by kind with pagination.

**Query parameters:**

- `kind`: optional queue kind filter. Kinds produced by the worker: `webhook-delivery`, `email-delivery`, `push-delivery`
- `limit`: page size, capped at `200` (handler default `50`)
- `offset`: items to skip (default `0`)

For `email-delivery` and `push-delivery` the `message.payload` is only `{ "eventId": "<uuid>", "topic": "<topic>" }` (no recipient, subject, body, user id or endpoint), and `lastError` is a redacted failure class such as `email-delivery: smtp data failed (smtp 451) via smtp.example.com` or `push-delivery: 1 of 1 subscription(s) failed: push: status 503 from fcm.googleapis.com` (host and status only, never the endpoint URL). Replaying such an entry re-renders the message from the stored domain event.

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "dlq-uuid",
      "kind": "webhook-delivery",
      "idempotencyKey": "idem-key",
      "attempts": 3,
      "lastError": "connection timeout",
      "createdAt": "2025-12-01T00:00:00Z",
      "message": {
        "kind": "webhook-delivery",
        "key": "idem-key",
        "payload": {},
        "attempt": 3,
        "max_attempts": 5,
        "available_at": 1733600000000
      }
    }
  ],
  "total": 12,
  "kind": "webhook-delivery"
}
```

Note: `kind` is only included in the response when a kind filter was applied.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.17 Replay DLQ Items

```http
POST /api/v1/admin/queue/dlq/replay
Content-Type: application/json
Authorization: Bearer <admin_token>
```

Re-enqueues DLQ entries either by ID list or by batch kind.

**Request:**

```json
{
  "ids": ["dlq-uuid-1", "dlq-uuid-2"]
}
```

- `ids`: optional array of DLQ entry UUIDs to replay individually
- `kind`: optional queue kind to replay in batch (`webhook-delivery`, `email-delivery`, `push-delivery`)
- `limit`: cap for batch replay when using `kind` (default handler page size)

At least one of `ids` or `kind` is required. When `ids` is provided, `kind` is ignored for those IDs.

**Response:** `200 OK`

```json
{
  "replayed": ["dlq-uuid-1"],
  "failed": {
    "dlq-uuid-2": "not found"
  }
}
```

A reason in `failed` is `invalid uuid`, `not found` or `could not be replayed` (the cause is in the server log).

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `INTERNAL`.

---

## 6.18 Get Queue Stats

```http
GET /api/v1/admin/queue/stats?kind=webhook-delivery
Authorization: Bearer <admin_token>
```

Returns queue depth, in-flight count, DLQ size, and oldest lag for a given queue kind.

**Query parameters:**

- `kind`: required, one of the kinds of 6.16

**Response:** `200 OK`

```json
{
  "kind": "webhook-delivery",
  "ready": 15,
  "processing": 2,
  "dlq": 3,
  "oldest_lag_ms": 45000,
  "visibility_timeout": 60
}
```

- `ready`: tasks waiting in the queue
- `processing`: tasks currently being processed
- `dlq`: dead-lettered tasks
- `oldest_lag_ms`: lag of the oldest ready task in milliseconds
- `visibility_timeout`: configured visibility timeout in seconds

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `INTERNAL`.

---

## 6.19 List Audit Logs

```http
GET /api/v1/admin/audit-logs?page=1&limit=50
Authorization: Bearer <admin_token>
```

Returns a page of audit logs, newest first.

**Query parameters:**

- `page`: page number (default `1`)
- `limit`: page size, capped at `200` (default `50`)
- `offset`: items to skip; overrides `page`
- `userId`, `resourceType`: exact filters
- `action`: a part of the action or of the path, such as an order id
- `startDate`, `endDate`: RFC3339 timestamps

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "audit-uuid",
      "actorKind": "user",
      "userId": "user-uuid",
      "action": "PATCH /api/v1/admin/orders/{id}/status",
      "resourceType": "admin",
      "resourceId": null,
      "method": "PATCH",
      "path": "/api/v1/admin/orders/order-uuid/status",
      "route": "/api/v1/admin/orders/{id}/status",
      "status": 204,
      "ipAddress": "127.0.0.1",
      "userAgent": "Mozilla/5.0",
      "requestId": "req-uuid",
      "metadata": null,
      "createdAt": "2025-12-01T00:00:00Z"
    }
  ],
  "pagination": { "page": 1, "perPage": 50, "totalItems": 1 }
}
```

`400` with `INVALID_USER_ID`, `INVALID_START_DATE` or `INVALID_END_DATE` reports a malformed filter.

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `AUDIT_NOT_CONFIGURED`, `AUDIT_QUERY_FAILED`, `INTERNAL`.

---

# Catalog operations (6.20–6.28)

Money is in whole rupiah; timestamps are RFC 3339 in UTC. Full schemas: [`openapi.yaml`](../../openapi.yaml).

## 6.20 Product List: Sort, Status and Stock Filters

```http
GET /api/v1/admin/products?page=1&limit=20&sort=price:asc&status=published&stockStatus=low
```

Other filters: `search` (title or slug), `category` and `brand` (slugs), `inStock`.

- `sort`: `name|price|stock|created|updated`, optional `:asc|:desc`. Bare `name|price|stock` sort ascending, bare `created|updated` descending. Default `created:desc`. `stock` = sum of variant stock. Invalid → `400 BAD_REQUEST`.
- `status`: `draft|published|archived` (omit for all). Invalid → 400.
- `stockStatus`: `in|low|out` (see 6.26). Invalid → 400.

Each `AdminProduct` (list and detail) has:

```json
{ "status": "published", "stockStatus": "low", "lowStockThreshold": null }
```

`lowStockThreshold` is the product override (`null` = tenant default). `POST /admin/products` and `PATCH /admin/products/{id}` accept `status` (default `published`) and `lowStockThreshold` (0..1000000; `null` on PATCH clears the override). Both also accept `weightGram`, the shipping weight of one unit (1..100000; `null` clears it), on the product and on each variant; `GET /admin/products/{id}` returns both. A draft or archived product disappears from the storefront (list, detail → 404, search, related, recommendations, favourites, flash sales) and cannot be added to a cart (`400 BAD_REQUEST`, "product is not available"); a line added earlier fails at checkout with `409 PRODUCT_UNAVAILABLE`, `details: {productId, slug}`, and nothing is reserved or ordered.

## 6.21 Bulk Price Update

```http
POST /api/v1/admin/products/bulk/price
Content-Type: application/json

{
  "items": [
    { "productId": "p-uuid-1", "price": 125000, "compareAt": 150000 },
    { "productId": "p-uuid-2", "price": 99000, "applyTo": "product" },
    { "variantId": "v-uuid-9", "price": 105000 }
  ]
}
```

- Product item: `productId`, `price`, optional `compareAt` (omit = keep, `null` = clear), optional `applyTo`:
  - `both` (default): sets the product price **and every variant price**, so listing and cart agree (the cart charges the variant price). Flattens per-variant price differences.
  - `product`: listing price only; the cart keeps charging each variant's own price.
  - `variants`: variant prices only (`compareAt` not allowed).
- Variant item: `variantId`, `price` (no `applyTo`/`compareAt`). A variant whose product is also targeted with `applyTo` `both|variants` is a `DUPLICATE`.

**Response:** `200 OK`

```json
{
  "data": {
    "updated": 3,
    "items": [
      { "productId": "p-uuid-1", "slug": "sepatu-lari", "price": 125000, "compareAt": 150000, "applyTo": "both", "variantsUpdated": 2 },
      { "productId": "p-uuid-2", "slug": "kaos", "price": 99000, "compareAt": null, "applyTo": "product", "variantsUpdated": 0 },
      { "variantId": "v-uuid-9", "productId": "p-uuid-3", "sku": "TOPI-1", "price": 105000 }
    ]
  }
}
```

## 6.22 Bulk Stock Update

```http
POST /api/v1/admin/products/bulk/stock

{ "items": [ { "variantId": "v-uuid-1", "stock": 40 }, { "variantId": "v-uuid-2", "delta": -3 } ] }
```

Each item sends exactly one of `stock` (absolute, ≥ 0) or `delta`. Deltas apply against the **live** stock after the row is locked, so concurrent checkouts are respected (stock 10, a checkout reserves 3, `delta +5` → 12). A result below zero rejects the row (`NEGATIVE_RESULT`); nothing is clamped. A result above 1000000000, or such a `stock`, is `OUT_OF_RANGE`. Products are locked before their variants (the same order as bulk price and import), so concurrent catalog writers do not deadlock; see the lock rules below for how this interacts with checkout. `inStock` of each touched product is recomputed.

**Response:** `200 OK`: `{"data": {"updated": 2, "items": [{"variantId", "productId", "sku", "stock", "inStock"}]}}` (`stock` after the update; `inStock` is `null` for products that did not change).

## 6.23 Bulk Status (Publish / Draft / Archive)

```http
POST /api/v1/admin/products/bulk/status

{ "items": [ { "productId": "p-uuid-1", "status": "draft" } ] }
```

**Response:** `200 OK`: `{"data": {"updated": 1, "items": [{"productId", "slug", "status"}]}}`. Visibility effects as in 6.20.

### Bulk rules (6.21–6.23)

- All-or-nothing; 1..500 items; body ≤ 1 MiB; unknown JSON fields are rejected.
- Targets are locked in id order with a 5 s lock timeout, so a bulk request never stalls checkout for longer.
- Lock order and strength (bulk price, bulk stock and import alike): products first, then variants, each in id order, all with `FOR NO KEY UPDATE`. Catalog writers therefore serialize against each other, but the product and variant locks do not conflict with the `FOR KEY SHARE` locks that foreign-key checks take. Checkout reserves stock (row-locks the variant) and then inserts `inventory_reservations` (key-share on the product), and add-to-cart inserts `cart_items` (key-share on product and variant). Add-to-cart never waits on a running catalog write; checkout waits only when it reserves a variant the catalog write already holds (and vice versa, bounded by the 5 s timeout), and checkout's variant-then-product order cannot form a cycle with the catalog writer's product-then-variant order.
- Residual cases, bounded by the 5 s lock timeout and answered as `409 CONFLICT` (retry): an import that changes a product's `slug` or a variant's `sku` (unique columns) upgrades that row lock to `FOR UPDATE` strength when it writes, which conflicts with key-share again for that row; a multi-item checkout that locks two variants in the opposite order to the catalog writer's id order can deadlock with it (as two such checkouts already can with each other). Postgres aborts one side; a checkout that loses gets `409 CONFLICT` with `details.retryable: true` (see the checkout contract) instead of the raw driver error.
- Errors (nothing is changed in any error case):
  - `400 BAD_REQUEST` (malformed, empty `items`) or `400 TOO_MANY_ROWS` (`details: {max, got}`)
  - `413 PAYLOAD_TOO_LARGE` (JSON envelope; the global `SECURITY_BODY_LIMIT_BYTES` cap, 1 MiB by default, answers in the same shape)
  - `409 CONFLICT`: a concurrent change held a lock > 5 s or a deadlock was detected; retry
  - `422 VALIDATION_FAILED` with every bad item:

```json
{
  "error": {
    "code": "VALIDATION_FAILED",
    "message": "one or more items are invalid; nothing was changed",
    "details": { "rows": [ { "index": 1, "field": "price", "code": "NEGATIVE", "message": "price must be zero or greater" } ] }
  }
}
```

  A number that does not fit the field, such as a barcode, is `400 BAD_REQUEST` for the whole request. Row codes: `MISSING`, `AMBIGUOUS` (both ids, or both `stock` and `delta`), `INVALID_UUID`, `NEGATIVE`, `NOT_FOUND` (missing or another store's id; never distinguished), `DUPLICATE`, `INVALID_STATUS`, `INVALID_APPLY_TO`, `NEGATIVE_RESULT`, `OUT_OF_RANGE`, `NOT_ALLOWED`.
- Side effects match single updates: catalog cache invalidation and one `product.*` event per changed value (6.28).
- Audit: besides the `/admin` middleware row, each bulk request that changed something writes one explicit row (`catalog.bulk.price|stock|status`, resource `catalog_bulk`) **in the same transaction**, with `metadata.items[] = {productId, variantId?, sku?, slug, changes: {field: {from, to}}}`, the actor user id and the server request id (chi's request id; a client-sent `X-Request-ID` is reused, which is how the row can be correlated with the client's request). The same request id and actor appear in the `product.*` event payloads.

## 6.24 Export Products (CSV)

```http
GET /api/v1/admin/products/export?search=&category=&brand=&inStock=&status=&stockStatus=
```

Streams `text/csv; charset=utf-8`, `Content-Disposition: attachment; filename="products-YYYYMMDD-HHMMSS.csv"`. One row per variant; a product without variants is one row with empty variant columns. Same filters as 6.20, no pagination.

Columns, in order: `sku, product_id, variant_id, title, slug, status, price, compare_at, variant_price, stock, stock_baseline, low_stock_threshold, in_stock, stock_status, category_slug, brand_slug, description, attributes, created_at, updated_at`.

- `stock_baseline` repeats `stock` at export time. Leave it alone when editing; the import uses it to protect sales made since the export (6.25).
- `attributes` is a JSON object; `in_stock`, `stock_status`, `created_at`, `updated_at` are informational (ignored on import).

**CSV conventions (both exports):** UTF-8 **with BOM** (decision: admins open the files in Excel with Indonesian regional settings, which garbles BOM-less UTF-8), comma delimiter, CRLF, RFC 4180 quoting. Text cells starting with `=`, `+`, `-`, `@`, TAB or CR are prefixed with `'` (formula-injection safety); numeric columns are never prefixed. Errors before the first byte return JSON; a failure mid-stream truncates the file (status already 200), so compare the row count with the list total. Download via `fetch` + blob (bearer token), not a bare link. Excel with an Indonesian list separator (`;`) opens a double-clicked comma file in one column; tell admins to use **Data > From Text/CSV** (delimiter: comma). The import accepts either `,` or `;`, so a file re-saved by Excel with `;` imports fine.

## 6.25 Import Products / Stock (CSV, dry run)

```http
POST /api/v1/admin/products/import?type=products&dryRun=true
Content-Type: multipart/form-data   (field "file")
```

- `type`: `products` or `stock` (required). `dryRun`: default `true`; send `false` to apply.
- File ≤ 5 MiB, ≤ 5000 data rows, CSV only (an `.xlsx` is `400 UNSUPPORTED_FILE`; non-UTF-8 is `400 INVALID_ENCODING`). This route is exempt from the global 1 MiB request-body cap (`SECURITY_BODY_LIMIT_BYTES`); the handler caps the multipart body at 5 MiB + 64 KiB and answers `413 PAYLOAD_TOO_LARGE` as JSON. Held in memory only; contents are never logged.
- Optional BOM; `,` or `;` delimiter detected on the header line; headers lower-case, any order. Unknown / duplicate / missing required header → `400 INVALID_HEADER | DUPLICATE_HEADER | MISSING_HEADER` with `details.header`; zero writes.
- `type=products`: required `sku`; optional `variant_id, product_id, title, slug, status, price, compare_at, variant_price, stock, stock_baseline, low_stock_threshold, category_slug, brand_slug, description, attributes`; ignored `in_stock, stock_status, created_at, updated_at` (so an export re-imports as is).
- `type=stock`: required `sku, stock`; optional `variant_id, stock_baseline`. Never creates anything; unknown keys are `UNKNOWN_SKU` / `UNKNOWN_VARIANT`.

**Row identity** (resolved for every row before anything is written):

1. `variant_id` present → that variant (`update`). A non-empty `sku` that differs from the stored SKU is `SKU_MISMATCH` (catches Excel-mangled SKUs such as `1.23E+12` instead of creating a duplicate); a variant without SKU gets the row's `sku` assigned (`type=products` only).
2. else `sku` found in this store → `update`.
3. else (unknown `sku`): with `product_id` → `create_variant` on that product; without → rows sharing the same `slug` (or slugified `title`) create **one** new product (`create`; every row of the group reports the same `slug`), unless that slug already names a product of this store (`create_variant`). Slugs and SKUs are unique per store, so other stores' products and SKUs never matter. A derived slug that another group of the same file claims explicitly gets `-2`…`-20` (skipping slugs this store already uses); an explicit slug used twice in the file, or a slug change onto another product of this store, is `SLUG_TAKEN`; assigning a SKU that another variant of this store already has (to a SKU-less variant via `variant_id`) is `SKU_TAKEN`.
4. `sku` and `variant_id` empty but `product_id` present → product-level update only (this is how products without variants export); a non-empty variant column on that row is `NO_VARIANT`.
5. nothing → `MISSING`.

A row carrying `variant_id` or `product_id` never creates a product. Keys must be unique in the file (`DUPLICATE_SKU`, `DUPLICATE_VARIANT`). Rows of one product must carry identical product-level cells (`CONFLICTING_PRODUCT_VALUES`); product-level changes appear on the product's first row.

**Empty cells:** `compare_at`, `low_stock_threshold`, `description`, `category_slug`, `brand_slug`: empty clears. Every other column: empty leaves the value unchanged (create defaults: status `published`, stock `0`, variant price = product price, attributes `{}`; `title` and `price` are required to create: `MISSING_FOR_CREATE`). `0` is a value, never "empty". A `'` before a formula trigger is removed, so `'=X` stores `=X` (text that literally starts with `'` plus a trigger cannot be stored through an import). `title` and `description` are compared ignoring CR characters (a CSV round trip turns CRLF into LF and drops a lone CR), so an unchanged export re-imports as `unchanged`.

**Prices:** `price` is the product (listing) price only; `variant_price` is what the cart charges. Editing only `price` leaves variant prices as they are, so listing and cart disagree: edit `variant_price` on every row of that product too (or use bulk price with `applyTo=both`).

**Stock and sales since the export** (no silent overselling):

| File `stock` vs `stock_baseline` | Live stock | Result |
|---|---|---|
| equal (cell untouched) | anything | no change |
| different | equals baseline | stock set to the file value |
| different | different from baseline and file | row rejected `STALE_STOCK` |

Without `stock_baseline`: `type=stock` sets absolute counts (its purpose); `type=products` refuses to change the stock of an existing variant (`STOCK_BASELINE_REQUIRED`). Stock always applies on create.

**Response:** `200 OK` (dry run, applied, or a commit with nothing to change) / `422 VALIDATION_FAILED` (any rejected row; `error.details` has the same object; nothing written in either mode):

```json
{
  "data": {
    "dryRun": true,
    "type": "products",
    "summary": { "total": 120, "create": 2, "createVariant": 1, "update": 10, "unchanged": 105, "rejected": 2 },
    "rows": [
      { "row": 2, "sku": "ABC-1", "variantId": "v-uuid", "productId": "p-uuid", "slug": "sepatu", "action": "update",
        "changes": { "stock": { "from": 4, "to": 10 }, "variant_price": { "from": 10000, "to": 12000 } }, "errors": [] },
      { "row": 3, "sku": "NEW-1", "slug": "sepatu-lari-2", "action": "create",
        "changes": { "title": { "from": null, "to": "Sepatu Lari" }, "price": { "from": null, "to": 250000 } }, "errors": [] },
      { "row": 7, "sku": "", "action": "reject", "changes": {},
        "errors": [ { "field": "sku", "code": "MISSING", "message": "sku, variant_id or product_id is required" } ] }
    ]
  }
}
```

Actions: `create`, `create_variant`, `update`, `unchanged`, `reject`. `row` is the spreadsheet row (header = row 1; blank rows count). Row codes: `MISSING`, `INVALID_ROW`, `INVALID_NUMBER`, `INVALID_UUID`, `NEGATIVE`, `OUT_OF_RANGE`, `INVALID_STATUS`, `INVALID_JSON`, `INVALID_SLUG`, `DUPLICATE_SKU`, `DUPLICATE_VARIANT`, `SKU_TAKEN`, `SKU_MISMATCH`, `PRODUCT_MISMATCH`, `SLUG_TAKEN`, `UNKNOWN_SKU`, `UNKNOWN_VARIANT`, `UNKNOWN_PRODUCT`, `MISSING_FOR_CREATE`, `UNKNOWN_CATEGORY`, `UNKNOWN_BRAND`, `CONFLICTING_PRODUCT_VALUES`, `NO_VARIANT`, `STALE_STOCK`, `STOCK_BASELINE_REQUIRED`.

Other errors: `400` (bad `type`/`dryRun`, missing file, `UNSUPPORTED_FILE`, `INVALID_ENCODING`, `EMPTY_FILE`, `INVALID_CSV` with `details.row`, `TOO_MANY_ROWS`, header errors), `413 PAYLOAD_TOO_LARGE`, `409 CONFLICT` (lock timeout, deadlock or a unique slug/SKU race: retry).

The preview is not stored: a commit re-plans the file in the transaction that writes, so show the **commit** response as the source of truth. Re-importing an unchanged file reports every row `unchanged`, writes nothing, emits no events and writes no audit row. A committed import writes one `catalog.import.commit` audit row (`resource_type: catalog_import`, metadata `{type, summary, rows: [...changed rows with from/to]}`) in the same transaction; a rejected run (either mode) writes `catalog.import.rejected` (`{type, dryRun, summary, rejected}`).

## 6.26 Low Stock: Inventory Filter, Tenant Default, Overview

Classification (`internal/catalog/lowstock.go`): `out` at stock 0, `low` at 1..threshold, `in` above. Per variant on the inventory list, per product (sum of variants) on the product list, export and overview; a product without variants follows its `inStock` flag. Threshold = product `lowStockThreshold`, else the tenant default, else `5`; `0` never reports low.

```http
GET /api/v1/admin/inventory?stockStatus=low      (or ?lowStock=true)
```

Items have `stockStatus` and `lowStockThreshold` (effective):

```json
{ "data": [ { "variantId": "v", "productId": "p", "sku": "A-1", "productTitle": "Topi", "price": 1000, "stock": 3, "stockStatus": "low", "lowStockThreshold": 5 } ] }
```

Tenant default: `GET /api/v1/admin/settings` → `data.inventory.lowStockThreshold` (absent = 5); `PATCH /api/v1/admin/settings` with `{"inventory": {"lowStockThreshold": 10}}` (integer 0..1000000, else 400).

Overview: `GET /api/v1/admin/analytics/overview` has `lowStockProducts` and `outOfStockProducts`.

## 6.27 Export Orders (CSV)

```http
GET /api/v1/admin/orders/export?status=PAID&search=&startDate=2026-03-01&endDate=2026-04-01
```

One row per order, newest first, same filters as `GET /admin/orders`. Dates are UTC: `startDate` inclusive, `endDate` **exclusive** (convert the user's local range before sending). Filename `orders-YYYYMMDD-HHMMSS.csv`; CSV conventions as 6.24.

Columns: `order_number, order_id, status, payment_status, customer_name, customer_email, currency, subtotal, discount, tax, shipping, total, voucher_code, items_count, courier, tracking_number, created_at, updated_at`.

## 6.28 Product Domain Events (Webhooks)

Topics `product.price_changed` (fields `price`, `compare_at`; variant price changes carry `variantId`/`sku`), `product.stock_changed`, `product.status_changed`. Payload:

```json
{ "tenantId": "t", "productId": "p", "slug": "sepatu", "variantId": "v", "sku": "A-1", "field": "stock", "old": 10, "new": 7,
  "source": "single|bulk|import", "requestId": "req-id", "actorUserId": "u" }
```

Emitted after commit by single updates (`PATCH /admin/products/{id}`, `PATCH /admin/products/{id}/stock`, `PATCH /admin/inventory/{variantId}`), bulk and import. Events are stamped with the tenant and delivered **only to that tenant's endpoints** (topic-subscribed or catch-all). Order, payment and shipment events are stamped with the emitting request's tenant (the payment webhook uses the order's tenant) and likewise reach only that tenant's endpoints; an event with no tenant reaches no endpoint. Payloads never contain customer data.

---

## 6.29 Download Order Invoice (PDF)

```http
GET /api/v1/admin/orders/{id}/invoice
Authorization: Bearer <admin_token>
```

Admin version of [Orders 4.6](orders.md#46-download-invoice-pdf) for any order
in the active tenant. Requires permission `orders:read` and an active tenant
membership. Every call is written to the audit log (`resource_type: admin`),
like other admin routes.

- Same response headers and PDF as the customer endpoint. The invoice number is
  shared: whichever side downloads first assigns it.
- Errors: `400 BAD_REQUEST` (invalid id), `401 UNAUTHORIZED`, `403 FORBIDDEN`
  (not staff, lacks `orders:read`, or not a member), `404 NOT_FOUND` (not in this tenant),
  `409 INVOICE_NOT_AVAILABLE` (not paid yet and no invoice issued), `500 INTERNAL`.

---

## 6.30 List Roles

```http
GET /api/v1/admin/roles
Authorization: Bearer <token>
```

Permission: `staff:read`. The seven staff roles in rank order with
their permissions; build role pickers from it. `owner`
can be granted only by an owner; every other role by any holder of
`staff:manage`.

**Response:** `200 OK`

```json
{
  "data": [
    { "role": "owner", "permissions": ["analytics:read", "catalog:read", "..."] },
    { "role": "admin", "permissions": ["..."] },
    { "role": "manager", "permissions": ["..."] },
    { "role": "catalog", "permissions": ["catalog:read", "catalog:write", "inventory:read", "inventory:write", "promotions:read"] },
    { "role": "fulfillment", "permissions": ["..."] },
    { "role": "support", "permissions": ["..."] },
    { "role": "analyst", "permissions": ["..."] }
  ]
}
```

---

## 6.31 List Staff

```http
GET /api/v1/admin/staff?page=1&limit=20
Authorization: Bearer <token>
```

Permission: `staff:read`. Memberships of the current tenant whose role is not
`customer`, ordered by role rank (owner, admin, manager, then the rest) and
then email. `limit` is clamped to `100`.

**Response:** `200 OK`

```json
{
  "data": [
    {
      "userId": "user-uuid",
      "name": "Jane",
      "email": "jane@shop.id",
      "role": "manager",
      "status": "ACTIVE",
      "createdAt": "2026-10-01T00:00:00Z",
      "updatedAt": "2026-10-25T00:00:00Z"
    }
  ],
  "pagination": { "page": 1, "perPage": 20, "totalItems": 3 }
}
```

`status` is the membership status (`INVITED`, `ACTIVE`, `SUSPENDED`); only
ACTIVE members can use their role.

---

## 6.32 Assign Staff

```http
POST /api/v1/admin/staff
Content-Type: application/json
Authorization: Bearer <token>
```

Permission: `staff:manage`.

```json
{ "email": "jane@shop.id", "role": "manager" }
```

Grants a staff role to a user who is **already a member of this tenant** (they
registered on this tenant's storefront). The email lookup is case-insensitive
and limited to this tenant's members: an unknown email and an account that
only exists in another tenant both return `404 USER_NOT_FOUND`, and nobody is
enrolled into the tenant by this call. There is no invitation flow. A
`SUSPENDED` membership is reactivated.

**Response:** `201 Created`: `{ "data": StaffMember }` (shape as in 6.31).

**Errors:**

- `400 VALIDATION_ERROR`: invalid JSON, missing email, unknown role, or role `customer`.
- `403 FORBIDDEN` (`details.required = "staff:manage"`): no `staff:manage`.
- `403 OWNER_REQUIRED`: role `owner` requested by a non-owner.
- `403 TENANT_FORBIDDEN`: the caller's own membership stopped being ACTIVE.
- `404 USER_NOT_FOUND`: no member of this tenant has that email.
- `409 STAFF_EXISTS`: the user is already staff; use 6.33.
- `409 EMAIL_NOT_VERIFIED`: the person has not confirmed the mail address yet; ask them to do so first.

When the server sends mail, somebody who becomes staff for the first time gets one with a link to choose a password, and is
signed out everywhere: the password they had as a customer no longer works, because somebody else may have registered their
address. Whoever has chosen a password through a mailed link before keeps it, and so does a platform administrator.

---

## 6.33 Change Staff Role

```http
PATCH /api/v1/admin/staff/{userId}
Content-Type: application/json
Authorization: Bearer <token>
```

Permission: `staff:manage`.

```json
{ "role": "support" }
```

**Response:** `200 OK`: `{ "data": StaffMember }`.

**Errors:**

- `400 VALIDATION_ERROR`: `userId` is not a UUID, unknown role, or role `customer` (use 6.34).
- `403 FORBIDDEN` / `403 TENANT_FORBIDDEN`: as in 6.32.
- `403 OWNER_REQUIRED`: the target is an `owner`, or the new role is `owner`, and the caller is not an owner.
- `404 STAFF_NOT_FOUND`: the user has no staff membership in this tenant.
- `409 LAST_OWNER`: the target is the only ACTIVE owner. A `SUSPENDED` owner is never protected and never counted.

Callers may change their own role, subject to `LAST_OWNER`.

---

## 6.34 Revoke Staff

```http
DELETE /api/v1/admin/staff/{userId}
Authorization: Bearer <token>
```

Permission: `staff:manage`. Sets the membership role back to `customer`; the
membership itself is kept so the person keeps storefront access.

**Response:** `204 No Content`.

**Errors:** `400 VALIDATION_ERROR`, `403 FORBIDDEN`, `403 OWNER_REQUIRED`,
`403 TENANT_FORBIDDEN`, `404 STAFF_NOT_FOUND`, `409 LAST_OWNER` (as in 6.33).

Staff mutations (6.32-6.34) run in one transaction serialized per tenant, and
the caller's role is re-read inside it, so concurrent changes can never leave
a tenant without an ACTIVE owner or let a just-demoted caller act on a stale
role.

---

## 6.35 Payments needing refund

```http
GET /api/v1/admin/payments/refund-needed?page=1&limit=20
Authorization: Bearer <admin_token>
```

Requires `refunds:write`. Lists the tenant's payments that need a manual refund: captured payments (`PAID`, or `PARTIALLY_REFUNDED` with money left to return) where

- the order is not in `paid`, `packed`, `shipped`, `out_for_delivery` or `delivered`: a late payment, or a paid order that staff cancelled (6.8); or
- another payment had already settled the order (a second payment for a paid order). `orderStatus` is then `paid` or later.

With `reversed: true` **do not pay the customer**, only record it (6.36): the provider took the money back already, for
example after a chargeback, or the payment pays for goods that were sent, because the other payment of the order was taken
back. With `refundInProgress: true` wait for a return of the order: its refund has an unknown outcome, so repeat it; or it is not
known whether the goods come back. Once they are `RECEIVED` the payment is the customer's, and once the return is
rejected it pays for the goods. Pay it back and mark it before the return is rejected. Any payment of an order can qualify, not only its latest one, so an order can appear more than once. Newest first (`paidAt` descending).

**Query parameters:** `page` (default `1`), `limit` (default `20`, capped at `100`).

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "payment-uuid",
      "orderId": "order-uuid",
      "orderNumber": "ORD-20261001-0001",
      "provider": "midtrans",
      "reference": "order-uuid",
      "amount": 150000,
      "orderStatus": "cancelled",
      "paidAt": "2026-10-01T08:30:00Z",
      "reversed": false,
      "refundInProgress": false,
      "customerEmail": "buyer@example.com"
    }
  ],
  "pagination": { "page": 1, "perPage": 20, "totalItems": 1 }
}
```

`reference` is the id of the payment in the provider's dashboard; an order that was paid twice has two. `amount` is what is still to be refunded: the paid amount less what return refunds already gave back. `orderNumber` and `customerEmail` are omitted when unknown. `paidAt` is the payment's last update time (when it became `PAID`).

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `INTERNAL`.

---

## 6.36 Mark payment refunded

```http
POST /api/v1/admin/payments/{id}/mark-refunded
Authorization: Bearer <admin_token>
```

Requires `refunds:write`. Records that a refund-needed payment (6.35) has been refunded. This is a **manual operations action**: no provider refund is triggered; refund the money at the provider first, then call this. The payment becomes `REFUNDED` and a `payment_events` row (`status: REFUNDED`, payload `event: "admin.mark_refunded"`) is written in the same transaction. Only a payment in the refund-needed set of the caller's tenant qualifies. The action is audited (`audit_logs.action = "payment.mark_refunded"`, `resource_type = "payment"`, metadata `tenantId`, `orderId`, `amount` = what this call recorded as refunded). Afterwards `GET /payments/{orderId}/status` reports `REFUNDED`, and the payment webhook treats `REFUNDED` as terminal (see [webhooks](webhooks.md)).

**Response:** `200 OK`

```json
{
  "data": { "id": "payment-uuid", "orderId": "order-uuid", "status": "refunded" }
}
```

**Errors:**

- `400 BAD_REQUEST`: `id` is not a UUID
- `409 NOT_REFUNDABLE`: the payment is not in the refund-needed set (already refunded, never paid, it is the payment that settled a paid order, or it belongs to another tenant), or a return of the order is open: the refund of the same payment is not finished, or its goods are not `RECEIVED` yet (`refundInProgress`, 6.35)

Common error codes: `UNAUTHORIZED`, `FORBIDDEN`, `BAD_REQUEST`, `NOT_REFUNDABLE`, `INTERNAL`.

The refund-needed payments are the late payments of the payment webhook (`payment.late`, see [webhooks](webhooks.md)) and the payments of paid orders that staff cancelled. Mark-refunded also sets the payment's `refundedAmount` to the paid amount, as the refund flow does for a full refund.

---

## 6.38 Product Images

| Endpoint | Request | Answer |
|---|---|---|
| `GET /api/v1/admin/products/{id}/images` | | `{"data": [ProductImage]}` in display order |
| `POST /api/v1/admin/products/{id}/images` | multipart: `file`, `altText`?, `position`? | `201 {"data": ProductImage}` |
| `PATCH /api/v1/admin/products/{id}/images/{imageId}` | `{"altText"?, "position"?}` | `200 {"data": ProductImage}` |
| `DELETE /api/v1/admin/products/{id}/images/{imageId}` | | `204` |

`ProductImage` is `{"id", "url", "altText", "position", "width"?, "height"?, "variants": {"thumb", "medium", "large"}}`,
each variant `{"url", "width", "height"}` with a longest side of 320, 800 and 1600 pixels.
An image is never enlarged. Images that were only linked have empty `variants`.

A JPEG, PNG, WebP or GIF of at most 5 MB and 6000 pixels per side; at most 10 images per
product. Positions have no gaps; a position past the end means the end. The image at
position 0 becomes the thumbnail. `PATCH /admin/products/{id}` with `images` (a list of
addresses) keeps the uploaded images whose address is in the list and removes the others.

Errors: `400 VALIDATION_ERROR`, `404 NOT_FOUND`, `409 LIMIT_REACHED`, `413
PAYLOAD_TOO_LARGE`, `415 UNSUPPORTED_MEDIA_TYPE`, `503 STORAGE_UNAVAILABLE`.

---

## 6.39 Bulk Order Status

`POST /api/v1/admin/orders/bulk/status` with `{"orderIds": [...], "status": "PACKED"}`, 1 to
100 ids, status `PACKED`, `SHIPPED`, `OUT_FOR_DELIVERY`, `DELIVERED` or `CANCELLED`. Each order follows
the rules of 6.8 on its own:

```json
{ "data": { "updated": ["0d1a..."],
  "failed": [{ "orderId": "77fe...", "code": "INVALID_STATE", "message": "cannot transition to equal or previous state" }] } }
```

The answer is `200` even when every order failed. `CANCELLED` is for unpaid orders only; a paid one is listed in
`failed` with `INVALID_STATE`, because it needs a refund and a decision of its own.

## 6.40 Export Customers and Inventory (CSV)

| Endpoint | Columns |
|---|---|
| `GET /api/v1/admin/customers/export` | `customer_id, name, email, phone, marketing_emails, orders, paid_total, first_order_at, last_order_at` |
| `GET /api/v1/admin/inventory/export` | `sku, title, product_id, variant_id, status, price, stock, low_stock_threshold, stock_status` |

The conventions of 6.24 apply. `paid_total` counts orders that were paid and not cancelled.
Send marketing mail only to customers with `marketing_emails = true`.

## 6.41 Low-Stock Alerts

With `PATCH /api/v1/admin/settings` `{"inventory": {"lowStockThreshold": 5, "lowStockAlerts": true}}`
the worker job `low_stock` (`JOB_LOW_STOCK_INTERVAL_SEC`, 300) tells active staff with
`inventory:read` once when a published variant falls to its threshold: an in-app notification of
type `inventory.low_stock` with `data` `{productId, variantId, sku, stock, threshold}`. The next one
follows after the variant was above the threshold. More than 10 variants in one check share a
notification with `data` `{count}`. Settings replace the whole `inventory` object.

## 6.42 Reviews

`GET /api/v1/admin/reviews` (`productId`, `rating`, `withPhotos`, `page`, `limit`) lists reviews
newest first with product, customer and photos. `DELETE /api/v1/admin/reviews/{id}` takes one down
with its photos and votes; it is audit-logged. `DELETE /api/v1/admin/questions/{id}` does the same with a product question,
its answer and votes. Both answer `204`, or `404 NOT_FOUND`.

## 6.43 Branding, Contact and Social Links

`PATCH /api/v1/admin/settings` with any of these keys changes what the public
`GET /api/v1/storefront/config` shows. A key is replaced as a whole and takes no other fields;
`null` or `""` clears a value. Invalid values answer `400 VALIDATION_ERROR` with `details.field`.

| Key | Fields |
|---|---|
| `branding` | `logoUrl`, `faviconUrl` (https), `primaryColor` (`#rrggbb`), `tagline` (at most 160 characters) |
| `contact` | `email`, `phone`, `whatsapp`, `address` (at most 500 characters) |
| `social` | `instagram`, `facebook`, `tiktok` (https) |

## 6.44 Loyalty Program

`GET` and `PUT /api/v1/admin/loyalty/program` read and replace the rules for points, tiers and
referrals. Fields and limits: [Loyalty](loyalty.md#5-set-the-program-staff). Both answer `404
FEATURE_DISABLED` while `LOYALTY_PROGRAM_ENABLED` is off and for stores that
`LOYALTY_PROGRAM_STORES` does not allow.

## 6.45 Products, Categories and Brands

| Endpoint | Answer |
|---|---|
| `GET /api/v1/admin/products` | a page of products, see 6.20 |
| `POST /api/v1/admin/products` | `201 {"data": {"id", "slug"}}` |
| `GET /api/v1/admin/products/{id}` | `200` with images, specs and variants |
| `PATCH /api/v1/admin/products/{id}` | `204` |
| `DELETE /api/v1/admin/products/{id}` | `204`; `409 CONFLICT` when an order has the product: archive it instead |
| `PATCH /api/v1/admin/products/{id}/stock` | `200 {"data": {"id", "inStock", "stock"}}` |
| `GET /api/v1/admin/categories`, `GET /api/v1/admin/brands` | all, with `productCount`, without paging |
| `POST /api/v1/admin/categories`, `POST /api/v1/admin/brands` | `201` with the new one |
| `PATCH /api/v1/admin/categories/{id}`, `PATCH /api/v1/admin/brands/{id}` | `200` with the changed one |
| `DELETE /api/v1/admin/categories/{id}`, `DELETE /api/v1/admin/brands/{id}` | `204`; its products and child categories stay, without it |

- `{id}` of a product is its id or its slug.
- `title` and `price` (or `name`) are required to create. Without a `slug` the server makes one from the title or name.
- `PATCH` changes only the fields that are sent; `null` clears a field that may be empty.
- A product has at most 500 `variants`, `images` and `specs` in a request (`400 VALIDATION_ERROR`), and a variant a stock of at
  most 1,000,000,000. A price is at most 1,000,000,000,000. Saving a product or its stock, the bulk
  changes (6.21 to 6.23) and imports (6.25) take turns, so that the shop stays fast: when others run for more than 15 seconds,
  the answer is `503 UNAVAILABLE` and nothing has changed. Send it again.
- `images` and `specs` replace the whole list. `variants` does not: an entry with an `id` changes that variant, one without
  adds a new variant, and the variants that are not listed stay. No endpoint deletes a single variant.
- A new variant without a `price` costs what the product does. The cart charges the price of the variant: when `price` of the
  product changes, the variants that cost the same as the product before get the new price too, and an only variant always
  does. Another variant with a price of its own keeps it. A price that is sent with the stored value counts as left out. When
  the product and a variant get new prices in one request while another variant is sent with the old price of the product, the
  answer is `409 PRICE_UNCLEAR` and nothing is saved: leave the price of that variant out, or save the product first.
- Send `stockBaseline` with the `stock` of a variant: the stock the form was opened with. When both are equal the stock
  stays; when the stock changed since, the answer is `409 STOCK_CHANGED` (`details: {variantId, stock}`) and
  nothing is saved. Without it, a `stock` that could be the one before orders took or gave back pieces in the last 12 hours is refused with the
  same code, because the form may only have repeated it. The message says what to do and can be shown.
- `PATCH .../stock` with `{"stock"}` sets the stock of the first variant, and creates it when the product has none.
  `{"inStock"}` sets the flag of the product. For one certain variant use `PATCH /admin/inventory/{variantId}`.

## 6.46 Order List and Detail

`GET /api/v1/admin/orders` lists the orders newest first, with customer, payment and shipment. Filters: `status` (`all` or
a status in capitals), `search` (order number, name or email of the customer), `startDate` (inclusive) and
`endDate` (exclusive), as RFC 3339 or `YYYY-MM-DD` in UTC. `page` and `limit` as usual (default 20, at most 100).

`GET /api/v1/admin/orders/{id}` adds the items, `shippingAddress`, `shippingOption` (`{courier, service, etd, cost,
weightGram}` as quoted at the checkout) and `notes`. Statuses are in capitals here, unlike in the customer's endpoints.

## 6.47 Voucher List, Statistics and Deletion

- `GET /api/v1/admin/vouchers` takes `search` (part of the code), `kind`, `page` and `limit`.
- `GET /api/v1/admin/vouchers/stats` answers `{"data": {"totalVouchers", "activeVouchers", "totalUsage"}}`.
- `DELETE /api/v1/admin/vouchers/{code}` answers `204`, or `409 CONFLICT` for a voucher that was used: set its `validTo`
  instead. It looks for the code as given, then in upper case.

## 6.48 Customers, Inventory and Settings

- `GET /api/v1/admin/customers` lists the customers who have ordered in this store, newest first. `q` is a part of the name or
  email.
- `GET /api/v1/admin/inventory` lists every variant. Filters: `q`, `stockStatus`, `lowStock` (6.26). Both lists are complete
  without `page` and `limit` ([paging](README.md#pagination)).
- `PATCH /api/v1/admin/inventory/{variantId}` takes `{"stock": 10}` or `{"delta": -2}` and answers with the new stock. A
  negative `stock` is `400 BAD_REQUEST`; a `delta` below zero stops at 0.
- `GET /api/v1/admin/settings` answers `{"data": {...}}` with every saved key. `PATCH` saves the keys that are sent, each as a whole,
  all or none, and answers like `GET`. The server checks `inventory` (6.26, 6.41), `branding`, `contact` and `social` (6.43); other keys are
  stored as they are.
- `POST /api/v1/admin/onboarding` saves its body, with `"completed": true`, as the setting `onboarding`.

---

## Permissions per endpoint

`owner` and `admin` hold every permission of the store. Rows marked **platform-admin** need `admin` in the global
`users.roles` as well as a staff role in the store; no role of a store grants them.

| Endpoint | Permission |
|---|---|
| `GET /admin/products`, `GET /admin/products/{id}`, `GET /admin/categories`, `GET /admin/brands` | `catalog:read` |
| `POST /admin/products`, `PATCH/DELETE /admin/products/{id}`, `POST /admin/categories`, `PATCH/DELETE /admin/categories/{id}`, `POST /admin/brands`, `PATCH/DELETE /admin/brands/{id}` | `catalog:write` |
| `POST /admin/products/bulk/price`, `POST /admin/products/bulk/status` | `catalog:write` |
| `GET /admin/products/export`, `GET /admin/products/{id}/images` | `catalog:read` |
| `POST /admin/products/{id}/images`, `PATCH/DELETE /admin/products/{id}/images/{imageId}` | `catalog:write` |
| `POST /admin/products/import` | `catalog:write` **and** `inventory:write` |
| `GET /admin/inventory`, `GET /admin/inventory/export` | `inventory:read` |
| `PATCH /admin/products/{id}/stock`, `PATCH /admin/inventory/{variantId}`, `POST /admin/products/bulk/stock` | `inventory:write` |
| `GET /admin/orders`, `GET /admin/orders/stats`, `GET /admin/orders/{id}`, `GET /admin/orders/{id}/invoice`, `GET /admin/orders/{id}/payment-proofs`, `GET /admin/orders/{id}/payment-proofs/{proofId}` | `orders:read` |
| `GET /admin/orders/export` (the file has names and emails) | `orders:read` **and** `customers:read` |
| `POST /admin/orders/bulk/status`, `PATCH /admin/orders/{id}/status`, `POST /admin/orders/{id}/shipment` | `orders:write` |
| `GET /admin/returns` | `returns:read` |
| `PATCH /admin/returns/{returnId}` | `returns:write` |
| `POST /admin/returns/{returnId}/refund`, `POST /admin/orders/{id}/confirm-payment`, `GET /admin/payments/refund-needed`, `POST /admin/payments/{id}/mark-refunded` | `refunds:write` |
| `GET /admin/customers`, `GET /admin/customers/export`, `GET /admin/newsletter/subscribers` | `customers:read` |
| `GET /admin/support/tickets`, `GET /admin/support/tickets/{ticketId}/messages`, `GET /admin/support/tickets/{ticketId}/events`, `GET /admin/reviews` | `support:read` |
| `PATCH /admin/support/tickets/{ticketId}`, `POST /admin/support/tickets/{ticketId}/messages`, `POST /admin/support/tickets/{ticketId}/read`, `DELETE /admin/reviews/{id}`, `DELETE /admin/questions/{id}` | `support:write` |
| `GET /admin/vouchers`, `GET /admin/vouchers/stats`, `POST /admin/vouchers/preview`, `GET /admin/flash-sales`, `GET /admin/flash-sales/{id}`, `GET /admin/bundles`, `GET /admin/bundles/{id}`, `GET /admin/products/{id}/price-tiers` | `promotions:read` |
| `POST /admin/vouchers`, `PUT /admin/vouchers/{code}`, `DELETE /admin/vouchers/{code}`, `POST /admin/flash-sales`, `PATCH /admin/flash-sales/{id}`, `POST /admin/bundles`, `PATCH/DELETE /admin/bundles/{id}`, `PUT /admin/products/{id}/price-tiers` | `promotions:write` |
| `GET /admin/analytics/overview`, `GET /admin/reports/sales-by-category`, `GET /admin/reports/sales-by-product`, `GET /admin/reports/conversion`, `GET /admin/reports/customers` | `analytics:read` |
| `GET /analytics/sales`, `GET /analytics/top-products`, `GET /analytics/overview` | `analytics:read` |
| `GET /admin/settings`, `GET /admin/loyalty/program`, `GET /admin/features`, `GET /admin/experiments` ([experiments.md](experiments.md)) | `settings:read` |
| `PATCH /admin/settings`, `POST /admin/onboarding`, `PUT /admin/loyalty/program`, `PUT /admin/features/{key}`, `PUT /admin/experiments/{key}` | `settings:write` |
| `GET /admin/roles`, `GET /admin/staff` | `staff:read` |
| `POST /admin/staff`, `PATCH /admin/staff/{userId}`, `DELETE /admin/staff/{userId}` | `staff:manage` |
| `POST/GET /admin/webhooks`, `PUT/DELETE /admin/webhooks/{id}`, `GET /admin/webhook-deliveries`, `POST /admin/webhook-deliveries/{id}/replay`, `GET /admin/queue/dlq`, `POST /admin/queue/dlq/replay`, `GET /admin/queue/stats`, `GET /admin/audit-logs` | **platform-admin** |

Each operation in `openapi.yaml` carries the same value as `x-permission` (a list when every listed permission is required).

### Adding an admin route (backend)

Register every new `/api/v1/admin` or `/api/v1/analytics` route in
`internal/app/routes_admin.go` with chi's `Method`, which accepts an
`http.Handler` (`Get`/`Post`/... only accept an `http.HandlerFunc` and will not
compile with a guard):

```go
a.Method(http.MethodGet, "/reports", rbac.Require(rbac.PermAnalyticsRead, d.Reports.List)) // tenant-scoped
p.Method(http.MethodGet, "/system", rbac.RequirePlatform(d.System.Get))                    // platform-global, inside the platform group
a.Method(http.MethodPost, "/import", rbac.RequireAll(d.Import.Run, rbac.PermCatalogWrite, rbac.PermInventoryWrite)) // needs both
```

Pick a permission from the list above (extend the matrix in
`internal/rbac/roles.go` and this table if none fits). A route registered
any other way is still blocked for customers by the group-level
`rbac.RequireStaff`, and `TestAdminRoutesAreGuarded` (`internal/app/routes_test.go`)
fails until it is wrapped and added to the test's expected-route table. Add
`x-permission` to its `openapi.yaml` operation.
