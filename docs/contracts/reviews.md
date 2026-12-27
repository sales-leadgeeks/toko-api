# Reviews Endpoints

> **Last Updated:** 2026-12-27

All review routes are scoped to a product. The `{id}` path parameter is the product UUID or slug. An unknown or unpublished product is `404 NOT_FOUND`.

## 7.1 List Product Reviews

```http
GET /api/v1/products/{id}/reviews?page=1&limit=10
```

Public endpoint. Returns reviews for the product ordered by newest first.

**Query parameters:**

- `page` — page number (default: 1)
- `limit` — page size (default: 10, maximum: 100)
- `sort` — `recent` (default, newest first), `rating` (highest first), `helpful` (most helpful first)

**Response:** `200 OK`

```json
[
  {
    "id": "review-uuid",
    "product_id": "product-uuid",
    "user_id": "user-uuid",
    "rating": 5,
    "comment": "Great product!",
    "photos": ["https://cdn.example.com/reviews/5b1c.../large.jpg"],
    "helpful_count": 3,
    "my_vote": null,
    "created_at": "2025-12-07T10:00:00Z",
    "updated_at": "2025-12-07T10:00:00Z",
    "tenant_id": "tenant-uuid"
  }
]
```

Note: the backend currently returns a raw array, not the standard `{ "data": ... }` envelope.

---

## 7.2 Get Review Stats

```http
GET /api/v1/products/{id}/reviews/stats
```

Public endpoint. Returns aggregate rating statistics for the product.

**Response:** `200 OK`

```json
{
  "total_reviews": 42,
  "average_rating": 4.5,
  "count_5_star": 30,
  "count_4_star": 8,
  "count_3_star": 2,
  "count_2_star": 1,
  "count_1_star": 1
}
```

Note: the backend currently returns a plain object, not the standard `{ "data": ... }` envelope.

---

## 7.3 Create Review

```http
POST /api/v1/products/{id}/reviews
Content-Type: application/json
Authorization: Bearer <token>
```

Requires authentication. Creates a review for the specified product on behalf of the authenticated user.

**Request:**

```json
{
  "rating": 5,
  "comment": "Great product!"
}
```

- `rating` — integer, required, 1–5
- `comment` — string, optional, at most 2000 characters. A review without text has an empty `comment`.

**With photos:** send `multipart/form-data` with `rating`, `comment` and up to five
`photos` (JPEG, PNG, WebP or GIF, at most 5 MB each). They are stored without their
metadata, such as the place they were taken. `413 PAYLOAD_TOO_LARGE` and `415
UNSUPPORTED_MEDIA_TYPE` refuse a file; `503 STORAGE_UNAVAILABLE` means that photos cannot
be stored now (`MEDIA_STORAGE_ENABLED`), and the review works without them.

Each customer can review a product once; a second review is `409 REVIEW_EXISTS`. Invalid input is `400 VALIDATION_ERROR`.

**Response:** `201 Created`

```json
{
  "id": "review-uuid",
  "product_id": "product-uuid",
  "user_id": "user-uuid",
  "rating": 5,
  "comment": "Great product!",
  "photos": [],
  "helpful_count": 0,
  "my_vote": null,
  "created_at": "2025-12-07T10:00:00Z",
  "updated_at": "2025-12-07T10:00:00Z",
  "tenant_id": "tenant-uuid"
}
```

Note: the backend currently returns a plain review object, not the standard `{ "data": ... }` envelope.

---

## 7.4 Delete Review

```http
DELETE /api/v1/products/{id}/reviews
Authorization: Bearer <token>
```

Requires authentication. The endpoint deletes the authenticated user's review for the product and returns `204 No Content`.

---

## 7.5 Vote a Review Helpful

```http
POST /api/v1/reviews/{reviewId}/vote
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:** `{"dir": "up"}` or `{"dir": "clear"}`

**Response:** `200 OK`

```json
{ "helpfulCount": 12, "myVote": "up" }
```

One vote per customer and review; repeating a vote changes nothing, and after `clear` `myVote` is `null`. Errors: `400 VALIDATION_ERROR`, `401 UNAUTHORIZED`, `403 OWN_REVIEW` (a customer's own review), `404 NOT_FOUND` (no such review in this store), `429 RATE_LIMIT_EXCEEDED` (30 votes per minute and customer, `RATE_LIMIT_VOTE_MAX`).
