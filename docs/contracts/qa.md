# Product Q&A Endpoints

> **Last Updated:** 2026-12-27

`{id}` is the id or the slug of the product. A question can be reached only through its own product and store; anything
else is `404 NOT_FOUND`. Only the list has a `data` envelope; the fields are in `snake_case`.

## 1. List Product Questions

```http
GET /api/v1/products/{id}/questions?page=1&limit=10&sort=recent
```

Public.

**Query parameters:**

- `page`: page number (default: 1)
- `limit`: page size (default: 10, maximum: 50)
- `sort`: `recent` (default, newest first), `popular` (most helpful first), `unanswered` (unanswered first); any other value
  counts as `recent`

With a valid token, `my_vote` is `"up"` or `null` for the caller. Guests always get `null`.

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "question-uuid",
      "product_id": "product-uuid",
      "user_id": "user-uuid",
      "question": "Apakah produk ini tahan air?",
      "answer": "Ya, produk ini memiliki rating IP67.",
      "answered_by": "admin-uuid",
      "answered_at": "2025-12-08T10:00:00Z",
      "status": "answered",
      "helpful_count": 12,
      "my_vote": null,
      "tenant_id": "tenant-uuid",
      "created_at": "2025-12-07T10:00:00Z",
      "updated_at": "2025-12-08T10:00:00Z"
    }
  ],
  "meta": {
    "page": 1,
    "limit": 10,
    "total": 42,
    "total_pages": 5
  }
}
```

**Status values:** `pending` | `answered`

---

## 2. Ask a Question

```http
POST /api/v1/products/{id}/questions
Content-Type: application/json
Authorization: Bearer <token>
```

Any signed-in customer of the store can ask.

**Request:**

```json
{
  "question": "Apakah produk ini tersedia dalam warna merah?"
}
```

- `question`: string, required, 10–500 characters

**Response:** `201 Created`

```json
{
  "id": "question-uuid",
  "product_id": "product-uuid",
  "user_id": "user-uuid",
  "question": "Apakah produk ini tersedia dalam warna merah?",
  "answer": null,
  "answered_by": null,
  "answered_at": null,
  "status": "pending",
  "helpful_count": 0,
  "my_vote": null,
  "tenant_id": "tenant-uuid",
  "created_at": "2025-12-08T10:00:00Z",
  "updated_at": "2025-12-08T10:00:00Z"
}
```

---

## 3. Answer a Question (Staff)

```http
POST /api/v1/products/{id}/questions/{questionId}/answer
Content-Type: application/json
Authorization: Bearer <token>
```

Requires a staff role with `support:write` or `catalog:write` in the store; others get `403 FORBIDDEN`.

**Request:**

```json
{
  "answer": "Ya, produk ini tersedia dalam warna merah, biru, dan hitam."
}
```

- `answer`: string, required, 10–1000 characters

**Response:** `200 OK`

The question with `status: "answered"`. A second answer replaces the first one.

---

## 4. Vote on a Question

```http
POST /api/v1/products/{id}/questions/{questionId}/vote
Content-Type: application/json
Authorization: Bearer <token>
```

**Request:**

```json
{
  "direction": "up"
}
```

- `direction`: `"up"` to upvote, `"clear"` to remove the vote. The older name `dir` is also accepted.

One vote per customer and question; repeating a vote changes nothing. Limited to 30 votes per minute and customer (`RATE_LIMIT_VOTE_MAX`).

**Response:** `200 OK`

```json
{
  "helpfulCount": 13,
  "myVote": "up"
}
```

---

## Error Codes

| HTTP | Code | Meaning |
|---|---|---|
| 400 | `INVALID_BODY` | The body is not valid JSON |
| 400 | `VALIDATION_ERROR` | A field is wrong (`details.field`) |
| 401 | `UNAUTHORIZED` | No valid token |
| 403 | `TENANT_FORBIDDEN` | The caller is not a member of the store |
| 403 | `FORBIDDEN` | The caller may not answer questions |
| 404 | `NOT_FOUND` | No such product or question |
| 429 | `RATE_LIMIT_EXCEEDED` | Too many votes, or more than 60 questions and support messages of one customer in an hour |
