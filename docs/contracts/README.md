# Documentation API Contract - Toko API

**Version:** 0.3.0  
**Base URL:** `https://api.toko.com/api/v1` (production) | `http://localhost:8080/api/v1` (development)  
**Last Updated:** 2026-12-27

`openapi.yaml` is the source of truth; where a contract document and the spec disagree, the spec wins.

## 📋 Table of Contents

- [Authentication](auth.md)
- [Catalog](catalog.md)
- [Search](search.md)
- [Cart](cart.md)
- [Checkout](checkout.md)
- [Orders](orders.md)
- [Payment](payment.md)
- [Promotions](promotions.md)
- [Notifications](notifications.md)
- [Newsletter](newsletter.md)
- [User Addresses](user.md)
- [Privacy & Account](privacy.md)
- [Returns & Support](customer-operations.md)
- [Live Updates](realtime.md) (order status and support chat)
- [Tenant Operations](operations.md)
- [Reviews](reviews.md)
- [Product Q&A](qa.md)
- [Loyalty](loyalty.md)
- [Web Push](push.md)
- [Favorites](favorites.md)
- [Product Alerts](alerts.md)
- [Feature Flags & Experiments](experiments.md)
- [Analytics](analytics.md) (revenue rule, tenant timezone, admin reports and CSV export)
- [Admin](admin.md)
- [Webhooks](webhooks.md)
- [Testing & Development](testing.md)
- [Frontend Guides](guides.md)

---

## Authentication

### Bearer Token
Gunakan token JWT di header untuk endpoint yang memerlukan autentikasi:

```http
Authorization: Bearer <access_token>
```

### Refresh Token
Refresh token disimpan dalam **HTTP-only cookie** dengan nama `refresh_token`.

**Access Token TTL:** 15 menit  
**Refresh Token TTL:** 30 hari

### Roles & Permissions
Endpoint admin diotorisasi berdasarkan role anggota di tenant aktif (`owner`,
`admin`, `manager`, `catalog`, `fulfillment`, `support`, `analyst`) dan daftar
`permissions` dari `GET /auth/me`. Matriks lengkap, aturan platform-admin, dan
urutan error: [auth.md 1.12](auth.md#112-roles--permissions). Izin per endpoint:
[admin.md](admin.md#permissions-per-endpoint).

---

## Error Handling

Semua error response menggunakan format standar, termasuk endpoint yang tidak ada (`404`), method yang salah (`405`), CSRF (`403`), dan panic (`500`):

```json
{
  "error": {
    "code": "ERROR_CODE",
    "message": "Human readable error message",
    "details": {}
  }
}
```

### Request ID

Every response has an `X-Request-Id` header (readable cross-origin). The API takes
over the id the request sent in the same header when it is at most 128 letters,
digits or `._:/+=-`, and generates one otherwise. A `5xx` answer repeats it as
`details.requestId`; the access log has the same id, so quote it when you report
an error.

`message` of a `5xx` is general. The cause is only in the server log.

### Resources of others

A resource of another customer or another store is answered exactly like one that
does not exist: `404`, or the `400` of an unknown id when the id is in the body.
Routes that need a signed-in user answer `403 TENANT_FORBIDDEN` when the user is
not a member of the store in `X-Tenant-ID`. Orders, favorites, notifications,
alerts, returns, tickets and the data export hold only the data of that store.
Addresses, the profile, sessions, privacy and push settings belong to the
account and are the same in every store.

### Common Error Codes

| Code | HTTP Status | Description |
|------|------------|-------------|
| `UNAUTHORIZED` | 401 | Token tidak valid atau expired |
| `FORBIDDEN` | 403 | Tidak memiliki akses ke resource |
| `NOT_FOUND` | 404 | Resource tidak ditemukan |
| `BAD_REQUEST` | 400 | Request payload tidak valid |
| `VALIDATION_ERROR` | 422 | Validasi input gagal |
| `INTERNAL` | 500 | Server error |
| `UNAVAILABLE` | 503 | Service sementara tidak tersedia |
| `CART_EXPIRED` | 404 | Cart sudah expired |
| `OUT_OF_STOCK` | 400 | Stok tidak cukup saat checkout (`details: {productId, slug}`) |
| `METHOD_NOT_ALLOWED` | 405 | Method tidak didukung; lihat header `Allow` |
| `CSRF_FAILED` | 403 | Token CSRF tidak ada atau tidak cocok; ambil cookie baru lalu ulangi |
| `REQUEST_TIMEOUT` | 408 | Request dibatalkan sebelum dilayani |
| `TOKEN_INVALID` | 400 | Tautan buletin tidak dikenal atau kedaluwarsa ([newsletter](newsletter.md)) |
| `VOUCHER_INVALID` | 400 | Voucher tidak valid atau expired |
| `VOUCHER_MIN_SPEND` | 400 | Tidak memenuhi minimum belanja |

---

## Pagination

Request dengan pagination menggunakan query parameters:

```
?page=1&limit=20
```

Response:

```json
{
  "data": [...],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 150
  }
}
```

**Limits:**
- Default: `20` items per page
- Maximum: `100` items per page

---

## Health & Monitoring

### 7.1 Liveness Probe

```http
GET /health/live
```

**Response:** `200 OK`, teks `ok`.

### 7.2 Readiness Probe

```http
GET /health/ready
```

**Response:** `200 OK` (service ready) atau `503 Service Unavailable` bila salah satunya `unavailable`
```json
{ "db": "ok", "redis": "ok" }
```
Nilai selain `ok` adalah `unavailable`. Tanpa database jawabannya `503`. Tanpa Redis jawabannya tetap `200`,
karena katalog dan checkout masih dilayani. Saat proses sedang berhenti jawabannya `503` dengan kode `UNAVAILABLE`.

While the process starts or stops the answer is `503` with the error code `UNAVAILABLE`.

---

## Rate Limiting

**Rate Limits:**
- **Public endpoints:** 100 requests per minute per IP
- **Authenticated endpoints:** 500 requests per minute per user
- **Admin endpoints:** 1000 requests per minute per admin

**Headers:**
```
X-RateLimit-Limit: 100
X-RateLimit-Remaining: 95
X-RateLimit-Reset: 1733600000
```

**Error Response (429 Too Many Requests):**
```json
{
  "error": {
    "code": "RATE_LIMIT_EXCEEDED",
    "message": "Too many requests, please try again later",
    "details": {
      "retryAfter": 60
    }
  }
}
```