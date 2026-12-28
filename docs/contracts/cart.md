# Cart Endpoints

> **Last Updated:** 2026-12-27

Every write request here accepts an optional [`Idempotency-Key`](README.md#idempotency-key).

Each change of a cart is one transaction together with its answer: after an error the cart is as it was, and
sending the request again is safe. Requests for one cart run one after the other.

**Who may use a cart.** A guest cart belongs to nobody: its id is enough. The cart from a merge (3.10), or from
`GET /carts?owner=me`, belongs to a customer. Send the bearer token on every cart request of a signed-in customer.

| Request on a customer's cart | Answer |
|---|---|
| Token of that customer | served |
| Token of somebody else | `404 NOT_FOUND`, like a cart that does not exist |
| No token | served |
| A token that is no longer valid: `GET /carts/{cartId}`, `POST .../apply-voucher`, `DELETE .../voucher` | served |
| A token that is no longer valid: every other cart request | `401 UNAUTHORIZED`: refresh the token and send the request again |

A cart of another store is `404 NOT_FOUND`, and so is `GET /carts/{cartId}` of an expired cart. An id that is not a
UUID is `400 BAD_REQUEST`.

**How long a cart lives.** A cart ends 7 days (`CART_TTL_HOURS`) after its last change, or after the last
`GET /carts`. Only a change starts the time until a [cart reminder](notifications.md) again; looking at
the cart does not.

## 3.1 Create Cart

```http
POST /api/v1/carts
Content-Type: application/json
```

**Request:**
```json
{
  "anonId": "client-generated-uuid"
}
```

**Response:** `201 Created`
```json
{
  "data": {
    "cartId": "cart-uuid",
    "anonId": "client-generated-uuid",
    "voucher": null
  }
}
```

- This is a guest cart, also when the request has a token.
- `anonId` is optional; the server creates one when it is absent. Keep `cartId` and `anonId` on the device.
- An `anonId` that already has an active cart gets that cart, with its voucher.

A cart has at most 100 lines. Adding another one, also with a bundle, answers `409 CART_FULL` (`details: {maxLines}`), whose
message can be shown. A merge takes over as many lines of the guest cart as fit.

### Find the active cart

```http
GET /api/v1/carts?anonId=client-generated-uuid
```

Answers `200` with `{"data": {"id", "anonId", "voucher"}}`: the active cart of `anonId`, or with `?owner=me` and a
token that of the signed-in customer. It is created when there is none. Read the lines with 3.2. Without
`anonId` and without `owner=me` the answer is `200` with an error body, code `NO_CONTENT`, also with a token.

---

## 3.2 Get Cart

```http
GET /api/v1/carts/{cartId}
```

**Response:** `200 OK`
```json
{
  "data": {
    "id": "cart-uuid",
    "anonId": "anon-uuid",
    "voucher": "DISC20",
    "items": [
      {
        "id": "item-uuid",
        "productId": "product-uuid",
        "variantId": "variant-uuid",
        "campaignId": null,
        "title": "Samsung Galaxy S24",
        "slug": "samsung-galaxy-s24",
        "qty": 2,
        "unitPrice": 12000000,
        "baseUnitPrice": 12000000,
        "subtotal": 24000000,
        "imageUrl": "https://cdn.toko.com/products/s24.jpg"
      }
    ],
    "bundles": [],
    "pricing": {
      "subtotal": 24000000,
      "discount": 4800000,
      "bundleDiscount": 0,
      "tax": 2112000,
      "shipping": 0,
      "total": 21312000
    },
    "currency": "IDR",
    "priceChanges": []
  }
}
```

Every line has its current price: the sale price of its flash sale while the sale runs and
has enough left, else the price of the variant or product. `priceChanges` lists the lines
whose price changed since the last answer that showed the cart (`[{"itemId", "productId", "variantId",
"title", "from", "to"}]`), and is empty otherwise.

`baseUnitPrice` of a line is the price of one piece without a flash sale or a quantity price, `campaignId` the
flash sale the line was added with.
`bundles` (`[{"bundleId", "name", "qty", "discount"}]`) are the bundles whose price the cart has
now, and `pricing.bundleDiscount` is what they save, as part of `pricing.discount`. See
[Promotions](promotions.md). `pricing.shipping` is always 0 in a cart; the checkout adds the shipping cost.

---

## 3.3 Add Item to Cart

```http
POST /api/v1/carts/{cartId}/items
Content-Type: application/json
```

**Request:**
```json
{
  "productId": "product-uuid",
  "variantId": "variant-uuid",
  "campaignId": "flash-sale-uuid",
  "qty": 1
}
```

- Send a `variantId`. Without one the product's only variant is taken; a product with several answers `400
  VARIANT_REQUIRED`, whose message can be shown. A product without variants cannot be ordered yet
  ([checkout](checkout.md) refuses it).
- `campaignId` is optional: the flash sale whose price the line gets ([promotions.md](promotions.md)).
- When the cart already has the product, variant and sale, `qty` is added to that line.

**Response:** `200 OK` with the whole cart, as in 3.2.

**Errors:**
- `400 BAD_REQUEST`: an id that is not valid, `qty` below 1, more than there is in stock (`"variant out of stock"`,
  `"requested quantity exceeds available stock"`, `"product out of stock"`), a product that is not for sale
  (`"product is not available"`), or a flash sale that is over or has too few pieces left
- `404 NOT_FOUND`: no such cart, product or variant
- `401 UNAUTHORIZED`: the cart belongs to a customer and the token of the request is no longer valid

---

## 3.4 Update Cart Item Quantity

```http
PATCH /api/v1/carts/{cartId}/items/{itemId}
Content-Type: application/json
```

**Request:**
```json
{
  "qty": 3
}
```

**Response:** `200 OK` with the whole cart.

**Errors:** as in 3.3; `404 NOT_FOUND` also when the item is not in this cart. `qty: 0` is `400`: remove the
item instead.

---

## 3.5 Remove Cart Item

```http
DELETE /api/v1/carts/{cartId}/items/{itemId}
```

**Response:** `200 OK` with the whole cart, also when the item was already gone.

`POST /api/v1/carts/{cartId}/bundles` adds a bundle: see [promotions.md](promotions.md#bundles).

---

## 3.6 Apply Voucher

```http
POST /api/v1/carts/{cartId}/apply-voucher
Content-Type: application/json
```

**Request:**
```json
{
  "code": "DISC20"
}
```

**Response:** `200 OK`
```json
{
  "data": { "discount": 4800000 },
  "valid": true,
  "promo": { "code": "DISC20", "discountType": "percent", "value": 20, "expiresAt": "2026-12-31T17:00:00Z", "minSubtotal": 100000 },
  "appliedSubtotal": 19200000,
  "finalTotal": 21312000
}
```

A cart has one voucher; a new one replaces it. `discountType` is `percent` (`value` 20 means 20%) or `amount` (`value` in rupiah). `expiresAt` and `minSubtotal` are left out when the voucher has none. `finalTotal` includes tax but not shipping.

**Errors:**

| HTTP | Code | `details.reason` |
|---|---|---|
| 400 | `VOUCHER_INVALID` | `NOT_FOUND` (also a code of another store), `NOT_STARTED`, `EXPIRED`, `USAGE_LIMIT`, `NO_ELIGIBLE_ITEMS` |
| 400 | `VOUCHER_MIN_SPEND` | `MIN_SPEND`, with `details.minSpend` |
| 400 | `VOUCHER_ALREADY_USED` | `PER_USER_LIMIT` |
| 400 | `BAD_REQUEST` | no code, or the cart is empty |

- The limit per customer is checked on the cart of a customer, not on a guest cart. When the voucher sets no
  `perUserLimit`, `VOUCHER_PER_USER_LIMIT_DEFAULT` (1) applies; `0` means no limit.
- A voucher that stops applying stays on the cart without a discount. The
  [checkout draft](checkout.md#checkout-draft) tells why, and the checkout then refuses the order.

---

## 3.7 Remove Voucher

```http
DELETE /api/v1/carts/{cartId}/voucher
```

**Response:** `200 OK`
```json
{
  "data": { "voucher": null },
  "valid": false
}
```

---

## 3.8 Get Shipping Quote

```http
POST /api/v1/carts/{cartId}/quote/shipping
Content-Type: application/json
```

**Request:**
```json
{
  "destination": "Jakarta Selatan",
  "courier": "jne"
}
```

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `destination` | string | Yes | Destination city. |
| `courier` | string | Yes | A courier the server allows: `SHIPPING_COURIERS`, only `jne` by default. |
| `weightGram` | integer | No | **Deprecated and ignored.** The weight comes from the cart lines, so the quote matches what checkout charges: a variant's `weightGram`, else its product's, else `SHIPPING_DEFAULT_WEIGHT_GRAM` per unit. A cart where no line has a weight is quoted as one parcel of the default weight. |

`POST /checkout` and `POST /checkout/draft` use the same rates, which are kept for 15 minutes (`SHIPPING_QUOTE_CACHE_TTL`). To check out, send `shippingService` = `<courier>-<service>` lower-cased (for example `jne` + `REG` = `jne-reg`); the cost of that service is what checkout charges.

**Response:** `200 OK`
```json
{
  "data": [
    {
      "courier": "jne",
      "service": "REG",
      "cost": 15000,
      "etd": "2-3"
    },
    {
      "courier": "jne",
      "service": "YES",
      "cost": 35000,
      "etd": "1"
    }
  ]
}
```

**Errors:** `400 BAD_REQUEST` (missing destination, empty or unsupported courier, invalid cart id), `401 UNAUTHORIZED` and `404 NOT_FOUND` (cart, see above), `429 RATE_LIMIT_EXCEEDED` (more than 30 in a minute, together
with checkout drafts and checkouts, or 200 in a day that the courier service had to answer), `502 SHIPPING_ERROR` (provider failure; with `details.retryable: false` the courier does not take the parcel to the city, and the message says so), `503 UNAVAILABLE` (no shipping provider configured).

---

## 3.9 Get Tax Quote

```http
POST /api/v1/carts/{cartId}/quote/tax
```

**Response:** `200 OK`
```json
{
  "data": {
    "tax": 2640000
  }
}
```

The rate is `PRICING_TAX_RATE_BPS`, 1100 (11%) by default; 0 is no tax. It is taken on the lines after the discounts of
bundles and voucher, like `pricing.tax` of the cart.

---

## 3.10 Merge Guest Cart to User Cart

```http
POST /api/v1/carts/merge
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:**
```json
{
  "cartId": "guest-cart-uuid"
}
```

**Response:** `200 OK`
```json
{
  "data": {
    "cartId": "user-cart-uuid"
  }
}
```

- Call it after the login. The answer names the customer's active cart, which is created when there is none.
- A product in both carts keeps the larger quantity. The voucher of the guest cart is not taken over.
- The guest cart then belongs to the customer and ends.
- Merging the customer's own active cart changes nothing.

**Errors:** `400 BAD_REQUEST` (no or an invalid `cartId`), `401 UNAUTHORIZED`, `403 TENANT_FORBIDDEN`,
`404 NOT_FOUND` (no such cart, or the cart of another customer).
