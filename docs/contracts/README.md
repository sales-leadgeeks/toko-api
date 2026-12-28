# API Contract

**Version:** 0.3.0  
**Base URL:** `https://<API host>/api/v1`, in development `http://localhost:8080/api/v1`  
**Last Updated:** 2026-12-27

[`openapi.yaml`](../../openapi.yaml) is the source of truth for paths, fields and status codes. These documents
explain what it cannot show: rules, limits and the order of steps. Where the two disagree, the spec wins.

## Contents

- [Authentication](auth.md)
- [Profile & Addresses](user.md)
- [Privacy & Account](privacy.md)
- [Catalog](catalog.md)
- [Search](search.md)
- [Cart](cart.md)
- [Checkout](checkout.md)
- [Orders](orders.md)
- [Payment](payment.md)
- [Promotions](promotions.md) (vouchers, flash sales, bundles, quantity prices)
- [Returns & Support](customer-operations.md)
- [Live Updates](realtime.md) (order status and support chat)
- [Notifications](notifications.md)
- [Web Push](push.md)
- [Newsletter](newsletter.md)
- [Reviews](reviews.md)
- [Product Q&A](qa.md)
- [Favorites](favorites.md)
- [Product Alerts](alerts.md)
- [Loyalty](loyalty.md)
- [Feature Flags & Experiments](experiments.md)
- [Tenant Operations](operations.md) (the store itself: configuration, onboarding, settings)
- [Admin](admin.md)
- [Analytics](analytics.md) (revenue rule, store timezone, admin reports and CSV export)
- [Webhooks](webhooks.md)
- [Testing & Development](testing.md)
- [Frontend Guides](guides.md)

---

## Every request

### The store

`X-Tenant-ID: <id of the store>` names the store. Send it with every request. Without it, a subdomain of the
shop's domain selects the store with that slug, and any other host the default store of the server. A value that is not a UUID is `400 MISSING_TENANT` on most public
endpoints, an empty list on those of products, categories, brands and recommendations, and `401 UNAUTHORIZED` on those for signed-in users. `GET /storefront/config` answers with the id and
the name of the store in use, or `404` for a store that does not exist.

### Access token

```http
Authorization: Bearer <access token>
```

An access token lives for 15 minutes (`ACCESS_TOKEN_TTL`). The refresh token lives for 30 days
(`REFRESH_TOKEN_TTL`) in the HTTP-only cookie `rt` (`REFRESH_COOKIE_NAME`), which is sent only to
`/api/v1/auth`. See [auth.md](auth.md).

A public endpoint ignores a token that is not valid and treats the caller as a guest. The endpoints that
need a token answer `401 UNAUTHORIZED`.

### CSRF token

A `POST`, `PUT`, `PATCH` or `DELETE` without a bearer token needs a CSRF token. This includes login,
register, refresh and the cart of a guest. A `GET` such as `/categories` sets the cookie `X-CSRF-Token` when the browser has none (not `/storefront/config` and
`/loyalty/program`, whose answers are cached for everybody); send its
value back in the header `X-CSRF-Token`. Otherwise the answer is `403 CSRF_FAILED`: do a `GET`, then send
the request again. The cookie lives for one day. Webhooks and `POST /newsletter/unsubscribe` need no token.

### Roles and permissions

Admin endpoints check the role of the caller in the store. Roles, permissions and the order of the
checks: [auth.md 1.12](auth.md#112-roles--permissions). Permission of each endpoint:
[admin.md](admin.md#permissions-per-endpoint).

### Feature switches

Optional features are off by default, and `GET /storefront/config` (`features`) tells which are on.
An endpoint of a feature that is off answers `404 FEATURE_DISABLED`.

### Idempotency-Key

Cart changes, `POST /checkout/draft`, `POST /payments/intent`, `POST /orders/{orderId}/cancel`,
`POST /orders/{orderId}/returns` and `POST /admin/returns/{returnId}/refund` accept the header
`Idempotency-Key`, a new UUID for each action. The server keeps a key for 10 minutes (`IDEMPOTENCY_TTL_SEC`):

- A second request with the key gets `409 IDEMPOTENT_REPLAY` while the first one runs and after it succeeded.
  Nothing happens twice, and the first answer is not repeated.
- When the first request fails (status 400 or higher), the key is free again.
- A key counts for one store, customer, method and path.
- Without Redis the server handles the request as if it had no key.

`POST /checkout` and `POST /loyalty/redeem` have stronger rules: they keep the key with what it created and repeat the
answer ([checkout.md](checkout.md#idempotency-key), [loyalty.md](loyalty.md#3-redeem-reward)).

### Request size

A body may have 1 MiB (`SECURITY_BODY_LIMIT_BYTES`). The uploads of payment proofs, review photos, product
images and CSV files have their own limits. Above the limit the answer is `413 PAYLOAD_TOO_LARGE`.

### Caching

An answer to a request with an `Authorization` header, and every answer under `/auth`, has
`Cache-Control: no-store`.

---

## Errors

Every error has the same form, also for an unknown path or a server failure:

```json
{
  "error": {
    "code": "ERROR_CODE",
    "message": "Human readable error message",
    "details": {}
  }
}
```

Decide by `code`, not by `message`. `details` is left out when there is nothing to add.

### Request ID

Every response has an `X-Request-Id` header (readable cross-origin). The API takes
over the id the request sent in the same header when it is at most 128 letters,
digits or `._:/+=-`, and generates one otherwise. A `5xx` answer repeats it as
`details.requestId`; the access log has the same id, so quote it when you report
an error.

`message` of a `5xx` is general, except for `502 SHIPPING_ERROR` and `502 SHIPPING_UNAVAILABLE` with
`details.retryable: false`, which name the city or the parcel as the reason. The cause is only in the server log.

### Resources of others

A resource of another customer or another store is answered exactly like one that
does not exist: `404`, or the `400` of an unknown id when the id is in the body.
Routes that need a signed-in user answer `403 TENANT_FORBIDDEN` when the user is
not a member of the store in `X-Tenant-ID`. Orders, favorites, notifications,
alerts, returns and tickets hold only the data of that store. Addresses, the
profile, sessions, privacy and push settings belong to the account and are the
same in every store. The data export holds the data of every store.

### Common error codes

| HTTP | Code | Meaning |
|------|------|---------|
| 400 | `BAD_REQUEST` | The request is malformed or a value is wrong |
| 400 | `INVALID_BODY` | The body is not valid JSON (some endpoints answer `BAD_REQUEST`) |
| 400 | `VALIDATION_ERROR` | A field is wrong; `details.field` often names it |
| 400 | `MISSING_TENANT` | `X-Tenant-ID` is not a UUID. Reports answer `TENANT_REQUIRED` |
| 401 | `UNAUTHORIZED` | The token is missing, wrong or expired: refresh it. Also when `X-Tenant-ID` is not a UUID |
| 403 | `TENANT_FORBIDDEN` | The user is not a member of the store |
| 403 | `FORBIDDEN` | The role lacks a permission (`details.required`) |
| 403 | `CSRF_FAILED` | The CSRF token is missing or wrong |
| 404 | `NOT_FOUND` | No such resource or endpoint |
| 404 | `FEATURE_DISABLED` | The feature is off on this server |
| 405 | `METHOD_NOT_ALLOWED` | The header `Allow` lists the methods of the endpoint |
| 408 | `REQUEST_TIMEOUT` | The request was cancelled before the server started it |
| 409 | `IDEMPOTENT_REPLAY` | The `Idempotency-Key` was already used |
| 413 | `PAYLOAD_TOO_LARGE` | The body is too large |
| 429 | `RATE_LIMIT_EXCEEDED` | Too many requests, see [Rate limits](#rate-limits) |
| 500 | `INTERNAL` | The server failed. A few endpoints use a code of their own |

The other codes are in the document of their endpoint.

---

## Pagination

`?page=1&limit=20` selects a page. Values that are not positive numbers count as absent. The default is 20
rows, and a limit above the maximum counts as the maximum: 100 for the catalog and most other lists. Lists that differ say so.

```json
{
  "data": [],
  "pagination": { "page": 1, "perPage": 20, "totalItems": 150 }
}
```

The staff lists of customers and inventory answer in full without `page` and `limit`, those of support tickets with
the last 1000. With one of them they use a default of 50, a maximum of 200, and answer with
`"meta": {"page", "limit", "total"}`.

---

## Rate limits

| Limit | Requests | Setting |
|---|---|---|
| All guests together, except under `/auth` | 12000 in 60 s | `RATE_LIMIT_GLOBAL` |
| One IP address | 240 in 60 s | `RATE_LIMIT_IP` |
| One signed-in user, or one address of guests | 120 in 60 s | `RATE_LIMIT_USER` |
| `/api/v1/admin/`, which the three above do not count: one signed-in user | 1200 in 60 s | `RATE_LIMIT_STAFF` |
| The same, answers `403` for one user; more requests are `429` | 120 in 60 s | `RATE_LIMIT_USER` |
| The same, one IP address | 2400 in 60 s | `RATE_LIMIT_STAFF_ADDRESS` |
| Support tickets, their messages, product questions and reviews of one customer | 60 in 3600 s | `RATE_LIMIT_WRITING` |
| Failed logins, password reset, email resend and two-factor together, per address | 10 in 300 s | `RATE_LIMIT_LOGIN` |
| Logins, per address | 60 in 300 s | `RATE_LIMIT_SIGN_IN` |
| Wrong passwords, per account | 50 in 900 s | `RATE_LIMIT_LOGIN_ACCOUNT` |
| New accounts, per address | 60 in 300 s | `RATE_LIMIT_REGISTER` |
| Password reset, per email address | 5 in 3600 s | `RATE_LIMIT_ACCOUNT_MAIL` |
| Email resend and the mail after a registration, per email address | 5 in 3600 s | `RATE_LIMIT_ACCOUNT_MAIL` |
| Mail after registrations and newsletter subscriptions, all together | 500 in 3600 s | `RATE_LIMIT_STRANGER_MAIL` |
| Mail about orders to addresses that were never confirmed, all together; more wait and are sent by hand | 1000 in 3600 s | `RATE_LIMIT_UNCONFIRMED_MAIL` |
| Alert mail to such addresses, the same way | 300 in 3600 s | `RATE_LIMIT_UNCONFIRMED_ALERT_MAIL` |
| Mail to one inbox under other spellings (`budi+1@example.com`, dots at Gmail) that were never confirmed; more are not sent, and the answer is the same | 20 a day | `RATE_LIMIT_INBOX_MAX` (no `_WINDOW_SEC`) |
| Newsletter, per address | 30 in 300 s | `RATE_LIMIT_NEWSLETTER` |
| Newsletter subscription, per email address | 5 in 86400 s | `RATE_LIMIT_NEWSLETTER_ADDRESS` |
| Test push, per user | 5 in 60 s | `RATE_LIMIT_PUSH_TEST` |
| Helpful votes, per user | 30 in 60 s | `RATE_LIMIT_VOTE` |
| Shipping quotes, checkout drafts and checkouts together, per user or address | 30 in 60 s | `RATE_LIMIT_SHIPPING_QUOTE` |
| Those of them that the courier service has to answer, per user or address | 200 in 86400 s | `RATE_LIMIT_COURIER` |
| The same for all guests together | 600 in 3600 s | `RATE_LIMIT_COURIER_GUESTS` |
| Searches of one visitor that are remembered; the answer to more is the same | 200 in 86400 s | `RATE_LIMIT_SEARCH_EVENT` |
| The same from one address, over all visitors | 1000 in 86400 s | `RATE_LIMIT_SEARCH_EVENT_ADDRESS` |
| Reviews with photos of one customer | 10 in 86400 s | `RATE_LIMIT_REVIEW_PHOTOS` |
| The same from one address, over all accounts | 50 in 86400 s | `RATE_LIMIT_REVIEW_PHOTOS_ADDRESS` |
| Tickets, messages, questions and reviews from one address, over all accounts | 600 in 86400 s | `RATE_LIMIT_WRITING_ADDRESS` |
| Saved searches from one address, over all accounts | 300 in 86400 s | `RATE_LIMIT_SAVED_SEARCH_ADDRESS` |
| Orders from one address, over all accounts | 400 in 86400 s | `RATE_LIMIT_ORDER_ADDRESS` |
| Transfer proofs from one address, over all accounts | 100 in 86400 s | `RATE_LIMIT_PROOF_ADDRESS` |
| Calls to the courier service from one address, over all accounts | 600 in 86400 s | `RATE_LIMIT_COURIER_ADDRESS` |
| Data export, per user | 5 in 3600 s | `RATE_LIMIT_DATA_EXPORT` |
| Product views, per user or address | 60 in 60 s | `RATE_LIMIT_PRODUCT_VIEW` |
| Experiment exposures, per user or address | 60 in 60 s | `RATE_LIMIT_EXPOSURE` |
| Callbacks of payment providers and couriers, per address | 3000 in 60 s | `RATE_LIMIT_CALLBACK` |

Of one address, 4 requests run at once (`HTTP_MAX_PER_ADDRESS`). The next 100 wait for their turn, for up to 30
seconds; the answer to more is `429 RATE_LIMIT_EXCEEDED`, too.

These are the defaults. `<setting>_MAX` and `<setting>_WINDOW_SEC` change them. Every request except the callbacks and `/admin` counts
towards the address, then the user, then all guests (only without a token). A refused one does not count towards the limit
that refused it, nor the ones after. One address can have 8 uploads and downloads of more than 256 KB under way; more
answer `429`, too. Without Redis nothing is limited.

The headers `X-RateLimit-Limit`, `X-RateLimit-Remaining` and `X-RateLimit-Reset` (Unix seconds) describe the
last limit that was checked. A browser on another origin can read them and `Retry-After`.

`429 Too Many Requests` has the header `Retry-After` in seconds and:

```json
{
  "error": {
    "code": "RATE_LIMIT_EXCEEDED",
    "message": "too many requests, please try again later",
    "details": { "retryAfter": 60 }
  }
}
```

---

## Health

`GET /health/live` and `GET /health/ready` are outside `/api/v1`.

- `live` answers `200` with the text `ok`.
- `ready` answers `200` with `{ "db": "ok", "redis": "ok" }`. A dependency that does not answer is `unavailable`.
  Without the database the status is `503`. Without Redis it stays `200`, because the catalog and the
  checkout still work.
- While the process starts or stops, `ready` answers `503 UNAVAILABLE` in the error form.
