# API design

The rules every endpoint follows. [`openapi.yaml`](../openapi.yaml) has the details of each endpoint,
[contracts](contracts/README.md) has examples, and the
[quick start](QUICK_START_FRONTEND.md) has code for a frontend.

## Addresses

Endpoints are below `/api/v1`, without a slash at the end. Outside of it are `/health/live`, `/health/ready`,
`/metrics` (`OBS_ENABLE_PROMETHEUS`, on by default) and `/debug/pprof` (`OBS_ENABLE_PPROF`, off by default).

Fields are added to an answer at any time. Nothing is renamed or removed without an entry in
[WEB_HANDOFF.md](WEB_HANDOFF.md).

## Answers

Most endpoints answer with `data`, lists also with `pagination`:

```json
{
  "data": [],
  "pagination": { "page": 1, "perPage": 20, "totalItems": 142 }
}
```

Older endpoints keep the form their clients read. Check the spec for:

- reviews, favorites, saved searches, push, loyalty profile, webhooks and the queue: the value without `data`;
- Q&A and loyalty transactions: `data` with `meta: {page, limit, total, total_pages}`;
- tickets, customers, inventory and bundles: `data` with `meta: {page, limit, total}`.

| Kind | Rule |
|---|---|
| Names | camelCase. Older answers have snake_case, for example reviews, Q&A, loyalty, favorites, webhooks and `/analytics`. |
| Money | Integer number of rupiah |
| Percentages | Basis points: `1000` is 10% |
| Times | RFC 3339 in UTC |
| Pages | `?page=1&limit=20`. The usual limit is 20, at most 100; a larger number is cut to the maximum. |

`204` has no body. Exports answer with a CSV or PDF file, live updates with `text/event-stream`.

## Errors

Every error has this form, also for unknown addresses, wrong methods, CSRF, limits and panics:

```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "text for a developer",
    "details": { "field": "email" }
  }
}
```

Clients decide by `code`. `message` can change. `/health/ready` is the exception: its `503` names the state of
the database and Redis.

| Status | When |
|---|---|
| `400` | The request is wrong: `BAD_REQUEST`, `VALIDATION_ERROR` with `details.field`, or a code of its own |
| `401` | No valid access token, or no valid refresh cookie |
| `403` | `CSRF_FAILED`, `TENANT_FORBIDDEN` (no member of the store), `FORBIDDEN` (`details.required` names the permission) |
| `404` | It does not exist, or it belongs to somebody else or another store. `FEATURE_DISABLED`: the feature is off. |
| `409` | It does not fit the current state, for example `PRICE_CHANGED`, `INVALID_STATE` or `IDEMPOTENT_REPLAY` |
| `413`, `415` | The body is too large, or a file has the wrong type |
| `422` | An import or bulk change has wrong rows, or an `Idempotency-Key` was used for another request |
| `429` | A rate limit, or too many streams |
| `5xx` | Our fault or that of a provider. The cause is only in the log. `details.requestId` finds it. |

Every answer has `X-Request-Id`. A request may bring its own.

## Signing in

1. `POST /auth/register` creates the account and answers with the user. It gives no token.
2. `POST /auth/login` answers with `accessToken` and sets the refresh cookie. An account with
   two-factor sign-in gets `401 TWO_FACTOR_REQUIRED` and finishes with `POST /auth/2fa/verify`.
3. Send `Authorization: Bearer <accessToken>`. The token lasts 15 minutes (`ACCESS_TOKEN_TTL`).
4. `POST /auth/refresh` exchanges the cookie for a new access token and a new cookie. The old cookie works
   for 30 more seconds; after that it ends the session.
5. `POST /auth/logout` ends this session, `POST /auth/logout/all` every session of the account.

The refresh cookie is `HttpOnly`, named `rt`, limited to `/api/v1/auth` and lasts 30 days
(`REFRESH_COOKIE_*`, `REFRESH_TOKEN_TTL`).

**CSRF.** A `POST`, `PUT`, `PATCH` or `DELETE` without a bearer token needs the header `X-CSRF-Token` with the value of
the cookie of the same name. Any `GET` sets the cookie, and JavaScript can read it. Callbacks of providers
and the one-click unsubscribe of mail programs need none, because they carry a secret of their own. Settings:
`SECURITY_CSRF_*`.

## Stores

The store of a request is the id in `X-Tenant-ID`. Without the header:

- When the API's host is a subdomain of the host in `PUBLIC_BASE_URL`, the subdomain selects the store with that slug.
  An unknown one selects the default store. Names such as `api` and `www` cannot be a slug.
- Otherwise it is the default store (`TENANT_DEFAULT_ID`, or the store with the slug `default`).

Who may do what:

- The catalog and guest carts need no account.
- Everything that belongs to a person needs a token and an active membership in the store.
  Otherwise the answer is `403 TENANT_FORBIDDEN`.
- `/admin` and `/analytics` need a staff role with the permission of the endpoint. Webhooks, webhook deliveries,
  the job queue and audit logs need the global role `admin` instead.
  The roles are in [contracts/auth.md](contracts/auth.md#112-roles--permissions).

## Repeating a request

A client that got no answer must be able to send the same request again.

- **Checkout** keeps the `Idempotency-Key` on the order. The same key answers `200` with the same order and
  `Idempotent-Replayed: true`. With another content it is `422 IDEMPOTENCY_KEY_REUSED`.
- **Loyalty redemption** keeps its key in the ledger and works the same way.
- **Other writes** of carts, returns, refunds, cancellation and payment intents remember the key in Redis for
  10 minutes (`IDEMPOTENCY_TTL_SEC`). While the first request runs, and after it succeeded, the same key answers
  `409 IDEMPOTENT_REPLAY`. After an error it can be used again. The first answer is not repeated. The key counts
  per store, user, method and path.

Without the header a request is handled normally.

## Checkout

1. The cart always has the current prices. `priceChanges` names what changed since the last look.
2. `POST /checkout/draft` calculates everything and saves nothing.
3. `POST /checkout` locks the lines of the cart, checks prices, stock and voucher, and creates the order and its
   reservations in one transaction. The customer never pays more than the cart showed: a higher price is refused
   with `PRICE_CHANGED` until the cart or the draft was read again.
4. The payment link is made after the transaction. When the provider fails, the order stays and
   `paymentUrl` is empty; `POST /payments/intent` tries again.
5. An order that is not paid in time becomes `expired` and gives back its stock. The worker does this
   ([periodic jobs](ops/RUNBOOK.md#periodic-jobs-worker)).

## Messages to customers

| Channel | About | Who decides |
|---|---|---|
| In-app | Payment, cancellation, shipment, saved searches, product alerts, cart reminders | |
| Mail | Orders, payment, shipment, returns, product alerts, cart reminders; account and newsletter | `/users/me/privacy`; `NOTIFY_EMAIL_*` for the whole installation |
| Web push | Payment, cancellation, shipment, cart reminders | `/push/preferences` |
| Webhooks | Events of a store for systems of the merchant | `/admin/webhooks` |

Customers can stop mail about the parcel, but not about the order, its payment and refunds. Marketing mail needs
their consent.

## Limits

| Limit | Default | Counted per |
|---|---|---|
| `RATE_LIMIT_GLOBAL` | 12000 in 60 s | installation, over all guests, except under `/auth` |
| `RATE_LIMIT_IP` | 240 in 60 s | address |
| `RATE_LIMIT_USER` | 120 in 60 s | user, or address of a guest |
| `RATE_LIMIT_STAFF`, `RATE_LIMIT_STAFF_ADDRESS` | 1200 and 2400 in 60 s | user, and address, for signed-in requests to `/api/v1/admin/`; the three above do not count these, except that a user gets at most `RATE_LIMIT_USER` answers `403` there |
| `RATE_LIMIT_LOGIN` | 10 in 300 s | address, over failed sign-ins, password, verification mail and two-factor |
| `RATE_LIMIT_SIGN_IN` | 60 in 300 s | address, every sign-in |
| `RATE_LIMIT_LOGIN_ACCOUNT` | 50 in 900 s | account, wrong passwords only; not from an address that is signed in |
| `RATE_LIMIT_REGISTER` | 60 in 300 s | address |
| `RATE_LIMIT_ACCOUNT_MAIL` | 5 in 3600 s | mail address, each for password reset and confirmation mail |
| `RATE_LIMIT_STRANGER_MAIL` | 500 in 3600 s | installation, over the mail for registrations and newsletter subscriptions |
| `RATE_LIMIT_UNCONFIRMED_MAIL`, `RATE_LIMIT_UNCONFIRMED_ALERT_MAIL` | 1000 and 300 in 3600 s | installation, in the worker: mail about orders, and alerts, to addresses that nobody has confirmed. More are tried again and become dead letters |
| `RATE_LIMIT_INBOX_MAX` | 20 a day | inbox behind other spellings of an address (`+` tags, dots at Gmail) that nobody has confirmed, each for password reset, confirmation and the other mail; more are not sent |
| `RATE_LIMIT_WRITING` | 60 in 3600 s | user, over support tickets, their messages, product questions and reviews |
| `RATE_LIMIT_NEWSLETTER` | 30 in 300 s | address |
| `RATE_LIMIT_NEWSLETTER_ADDRESS` | 5 in 86400 s | mail address |
| `RATE_LIMIT_PUSH_TEST` | 5 in 60 s | user |
| `RATE_LIMIT_VOTE` | 30 in 60 s | user |
| `RATE_LIMIT_SHIPPING_QUOTE` | 30 in 60 s | user, or address of a guest, over quotes, drafts and checkouts |
| `RATE_LIMIT_COURIER`, `RATE_LIMIT_COURIER_GUESTS` | 200 in 86400 s, and 600 in 3600 s | user or address of a guest, and all guests together; only quotes that are not cached |
| `RATE_LIMIT_COURIER_ADDRESS`, `RATE_LIMIT_ORDER_ADDRESS`, `RATE_LIMIT_PROOF_ADDRESS`, `RATE_LIMIT_WRITING_ADDRESS`, `RATE_LIMIT_SAVED_SEARCH_ADDRESS`, `RATE_LIMIT_SEARCH_EVENT_ADDRESS` | 600, 400, 100, 600, 300 and 1000 in 86400 s | address, over all its accounts: calls to the courier service, orders, transfer proofs, what `RATE_LIMIT_WRITING` counts, saved searches, searches that are remembered. Only requests that succeed count |
| `RATE_LIMIT_DATA_EXPORT` | 5 in 3600 s | user |
| `RATE_LIMIT_REVIEW_PHOTOS`, `RATE_LIMIT_REVIEW_PHOTOS_ADDRESS` | 10 and 50 in 86400 s | user, and address over all its accounts: reviews with photos, also those that fail later |
| `RATE_LIMIT_SEARCH_EVENT` | 200 in 86400 s | user, or address of a guest; more searches are not remembered, without an error |
| `RATE_LIMIT_PRODUCT_VIEW`, `RATE_LIMIT_EXPOSURE` | 60 in 60 s | user, or address of a guest |
| `RATE_LIMIT_CALLBACK` | 3000 in 60 s | address, for payment providers and couriers |

Each is set by `<name>_MAX` and `<name>_WINDOW_SEC` (alert mail has the window of `RATE_LIMIT_UNCONFIRMED_MAIL`). The first three apply to every other request below `/api/v1` except the callbacks. A request that a limit refuses does not count for it. The
addresses in `RATE_LIMIT_EXEMPT_ADDRESSES` do not count for the first three as guests, nor for those over all accounts of an address. Above a limit the answer is `429 RATE_LIMIT_EXCEEDED` with `Retry-After`. The windows slide and are counted in Redis; without
Redis nothing is limited.

Of one address, `HTTP_MAX_PER_ADDRESS` (4) requests run at once in each process, whatever they are. The others wait
for up to 30 seconds, at most 100 of them; then the answer is `429`, too. Event streams and the addresses in
`RATE_LIMIT_EXEMPT_ADDRESSES` do not wait.

The address of a client is the connection's own address. Only when that is a proxy listed in `TRUSTED_PROXIES`
(default: the same machine) the API reads `X-Forwarded-For`, from the right, and takes the first address that is
not a listed proxy. List every proxy between the internet and the API, otherwise all clients share one limit.

A body may have 1 MiB (`SECURITY_BODY_LIMIT_BYTES`). Imports and file uploads have limits of their own.
