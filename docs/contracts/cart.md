# Cart Endpoints

> **Last Updated:** 2026-12-27

**Idempotency-Key.** The cart write routes (`POST /carts`, `POST /carts/{cartId}/items`, `PATCH`/`DELETE /carts/{cartId}/items/{itemId}`, `POST /carts/{cartId}/apply-voucher`, `DELETE /carts/{cartId}/voucher`, `POST /carts/{cartId}/quote/shipping`, `POST /carts/{cartId}/quote/tax`, `POST /carts/merge`) accept an optional `Idempotency-Key` header:

- Same key while the first request is still in flight, or after it succeeded (status < 400): `409 IDEMPOTENT_REPLAY` (`{"error":{"code":"IDEMPOTENT_REPLAY","message":"duplicate request"}}`); the handler does not run again. The key is kept for `IDEMPOTENCY_TTL_SEC` (default 600 s).
- A non-2xx response (or a server panic) releases the key, so a retry with the same key reaches the handler again.
- If the idempotency store (Redis) is unavailable the request is served **without** idempotency rather than failing (fail open; logged and counted in `toko_idempotency_fail_open_total`).
- A key is scoped to the store, the signed-in user, the method and the path.

**Who may use a cart.** A guest cart belongs to nobody: whoever has its id may use it. Merging it (3.10) or signing in gives a cart that belongs to a customer. Send the bearer token on every cart request of a signed-in customer.

| Request on a customer's cart | Answer |
|---|---|
| Token of that customer | served |
| Token of somebody else | `404 NOT_FOUND`, like a cart that does not exist |
| No token, or one that is not valid: `GET /carts/{cartId}`, `POST .../apply-voucher`, `DELETE .../voucher` | served |
| No token, or one that is not valid: every other cart request | `401 UNAUTHORIZED`: refresh the token and send the request again |

A cart of another store is `404 NOT_FOUND`. An id that is not a UUID is `400 BAD_REQUEST`.

## 3.1 Create Cart (Guest)

```http
POST /api/v1/carts
Content-Type: application/json
```

**Request:**
```json
{
  "anonId": "optional-client-generated-uuid"
}
```

**Response:** `201 Created`
```json
{
  "data": {
    "cartId": "uuid",
    "anonId": "uuid",
    "voucher": null
  }
}
```

**Notes:**
- Jika `anonId` tidak diberikan, server akan generate baru
- Simpan `cartId` dan `anonId` di localStorage untuk guest checkout
- Cart expired setelah 7 hari tidak aktif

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
        "title": "Samsung Galaxy S24",
        "slug": "samsung-galaxy-s24",
        "qty": 2,
        "unitPrice": 12000000,
        "subtotal": 24000000
      }
    ],
    "pricing": {
      "subtotal": 24000000,
      "discount": 4800000,
      "tax": 1920000,
      "shipping": 15000,
      "total": 21135000
    },
    "currency": "IDR"
  }
}
```

Every line has its current price: the sale price of its flash sale while the sale runs and
has enough left, else the price of the variant or product. `priceChanges` lists the lines
whose price changed since the cart was last read (`[{"itemId", "productId", "variantId",
"title", "from", "to"}]`), and is empty otherwise.

`baseUnitPrice` of a line is the price of one piece without a flash sale or a quantity price.
`bundles` (`[{"bundleId", "name", "qty", "discount"}]`) are the bundles whose price the cart has
now, and `pricing.bundleDiscount` is what they save, as part of `pricing.discount`. See
[Promotions](promotions.md).

---

## 3.3 Add Item to Cart

```http
POST /api/v1/carts/{cartId}/items
Content-Type: application/json
Authorization: Bearer <token> (optional untuk guest)
```

**Request:**
```json
{
  "productId": "product-uuid",
  "variantId": "variant-uuid",
  "qty": 1
}
```

**Response:** `200 OK`
Returns updated cart (sama dengan Get Cart response)

**Error Cases:**
- `400 BAD_REQUEST`: id tidak valid, `qty` tidak positif, qty melebihi stock (`"variant out of stock"`, `"requested quantity exceeds available stock"`), atau produk tidak dijual (`"product is not available"`)
- `404 NOT_FOUND`: cart, product atau variant tidak ditemukan
- `401 UNAUTHORIZED`: cart milik customer dan request tanpa token yang valid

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

**Response:** `200 OK`
Returns updated cart

**Error Cases:** sama dengan 3.3; `404 NOT_FOUND` juga bila item tidak ada di cart ini.

---

## 3.5 Remove Cart Item

```http
DELETE /api/v1/carts/{cartId}/items/{itemId}
```

**Response:** `200 OK`
Returns updated cart, also when the item was already gone.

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
  "promo": { "code": "DISC20", "discountType": "percent", "value": 20, "expiresAt": "2025-12-31T17:00:00Z", "minSubtotal": 100000 },
  "appliedSubtotal": 19200000,
  "finalTotal": 21312000
}
```

`discountType` is `percent` (`value` 20 means 20%) or `amount` (`value` in rupiah). `expiresAt` and `minSubtotal` are left out when the voucher has none. `finalTotal` includes tax but not shipping.

**Error Cases:**
- `400 VOUCHER_INVALID`: voucher tidak ditemukan, belum berlaku, sudah berakhir, kuotanya habis, atau tidak berlaku untuk produk di keranjang
- `400 VOUCHER_MIN_SPEND`: subtotal belum memenuhi minimum belanja (`details.minSpend`)
- `400 VOUCHER_ALREADY_USED`: batas pemakaian per pelanggan sudah tercapai
- `details.reason` menyebut aturannya: `NOT_FOUND`, `NOT_STARTED`, `EXPIRED`, `MIN_SPEND`, `NO_ELIGIBLE_ITEMS`, `USAGE_LIMIT`, `PER_USER_LIMIT`
- Batas per pelanggan: `perUserLimit` kosong berarti default (`VOUCHER_PER_USER_LIMIT_DEFAULT`), `0` berarti tanpa batas
- Kode yang tidak dikenal atau milik tenant lain dijawab `400 VOUCHER_INVALID` (`voucher tidak ditemukan`). Voucher bersifat per tenant; kode dari tenant lain diperlakukan sama dengan kode yang tidak ada. Checkout menerapkan aturan yang sama dan menolak pesanan bila voucher tidak berlaku (lihat [checkout.md](checkout.md)).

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
| `courier` | string | Yes | One of the supported couriers below. There is no default: an empty or unsupported courier is `400 BAD_REQUEST` (it no longer falls back to `jne`). |
| `weightGram` | integer | No | **Deprecated and ignored.** The weight comes from the cart lines, so the quote matches what checkout charges: a variant's `weightGram`, else its product's, else `SHIPPING_DEFAULT_WEIGHT_GRAM` per unit. A cart where no line has a weight is quoted as one parcel of the default weight. |

Rates come from the same server-side quoter (15-minute cache) that `POST /checkout` and `POST /checkout/draft` use. To check out, send `shippingService` = `<courier>-<service>` lower-cased (for example `jne` + `REG` = `jne-reg`); the cost of that service is what checkout charges.

**Response:** `200 OK`
```json
{
  "data": [
    {
      "service": "REG",
      "description": "Regular Service",
      "cost": 15000,
      "etd": "2-3 days",
      "note": ""
    },
    {
      "service": "YES",
      "description": "Yakin Esok Sampai",
      "cost": 35000,
      "etd": "1 day",
      "note": ""
    }
  ]
}
```

**Errors:** `400 BAD_REQUEST` (missing destination, empty or unsupported courier, invalid cart id), `401 UNAUTHORIZED` and `404 NOT_FOUND` (cart, see above), `502 SHIPPING_ERROR` (provider failure), `503 UNAVAILABLE` (no shipping provider configured).

**Supported Couriers:**
- `jne` - JNE
- `pos` - Pos Indonesia
- `tiki` - TIKI
- `sicepat` - SiCepat
- `jnt` - J&T Express

---

## 3.9 Get Tax Quote

```http
POST /api/v1/carts/{cartId}/quote/tax
```

**Response:** `200 OK`
```json
{
  "data": {
    "tax": 1920000
  }
}
```

**Note:** Tax rate = 10% (1000 basis points)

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

**Notes:**
- Gunakan endpoint ini setelah user login
- Guest cart akan di-merge ke user cart, lalu menjadi milik customer dan expired
- Item yang sama di kedua cart memakai quantity yang lebih besar
- Merge cart aktif milik customer sendiri tidak mengubah apa pun
