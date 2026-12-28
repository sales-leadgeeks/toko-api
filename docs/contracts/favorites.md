# Favorites Endpoints

> **Last Updated:** 2026-12-27

All endpoints need a signed-in member of the store. The answers have no `data` envelope.

## 8.1 List User Favorites

```http
GET /api/v1/favorites
Authorization: Bearer <token>
```

The favorite products of the customer in this store, the latest 1000 first, without paging.

**Response:** `200 OK`

```json
[
  {
    "product_id": "product-uuid",
    "product_name": "Samsung Galaxy S24",
    "product_slug": "samsung-galaxy-s24",
    "price": 12000000,
    "image_url": "https://cdn.toko.com/products/s24.jpg",
    "created_at": "2025-12-07T10:00:00Z"
  }
]
```

`image_url` is `""` when the product has no picture.

---

## 8.2 Toggle Favorite

```http
POST /api/v1/favorites
Content-Type: application/json
Authorization: Bearer <token>
```

Adds the product to favorites if it is not already favorited; otherwise removes it.

**Request:**

```json
{
  "productId": "product-uuid"
}
```

**Response:** `200 OK`

```json
{
  "favorited": true
}
```

`favorited` tells whether the product is a favorite now. The request has no `Idempotency-Key`: sending it twice
adds and removes the product.

**Errors:** `400 INVALID_BODY`, `400 INVALID_PRODUCT_ID`, `404 NOT_FOUND` when no published product of the store has the id. A favorite whose product was unpublished since can still be removed.

---

## 8.3 Check Favorite Status

```http
GET /api/v1/favorites/{id}
Authorization: Bearer <token>
```

`{id}` is the id of the product, not its slug (`400 INVALID_PRODUCT_ID`). An unknown product is `false`.

**Response:** `200 OK`

```json
{
  "favorited": true
}
```
