# Web handoff: API changes for the storefront

This file is the working agreement between `toko-api` and the `toko` storefront
and admin. It lists every API change the web client should adopt. It needs no
other context: `openapi.yaml` holds the full schemas of anything already built.

## How to read an entry

| State | Meaning |
|---|---|
| `planned` | The shape is decided. Build against it with mocks. It is not deployed yet and may be missing from `openapi.yaml`. |
| `live` | On `main`, in `openapi.yaml`, and the "Deploy Production" run succeeded. |
| `changed` | A published shape had to change. The difference is at the top of the entry. |

A published entry is a promise. Fields may be added; nothing listed here is
removed or renamed without a `changed` note.

An entry marked **Built** is finished and tested in code but still waits for its
release, so its state stays `planned`.

## Conventions

- Base path: `/api/v1`. Every request carries `X-Tenant-ID` as today.
- JSON is camelCase, except favorites, Q&A rows, review rows, loyalty, the answers of voucher create and
  update, `/admin/vouchers/preview`, `/admin/webhooks`, webhook deliveries, `/admin/queue/*`, the push `types` and
  `/analytics/*` except `/analytics/overview`, which are snake_case. `openapi.yaml` has each name.
- Money is an integer number of rupiah.
- Percentages are basis points: `1000` is 10%.
- Timestamps are RFC 3339 in UTC.
- Errors: `{"error": {"code": "...", "message": "...", "details": {...}}}`. Branch
  on `code`, never on `message`. Treat an unknown code as its HTTP status.
- Page lists: `?page=1&limit=20`, answered with
  `pagination: {page, perPage, totalItems}`. Lists whose client already reads
  `meta: {page, limit, total, total_pages}` (Q&A, loyalty) keep that form.
- "Signed in" means `Authorization: Bearer <accessToken>`. In `apiClient`, pass
  `requiresAuth: true`, otherwise the token is not sent.
- A feature behind a flag answers `404 FEATURE_DISABLED` while the flag is off.
  Hide the feature in that case. `GET /storefront/config` (WEB-47) reports which
  features are on.

## Index

| ID | Topic | State | Wave |
|---|---|---|---|
| [WEB-01](#web-01-voucher-errors-at-checkout) | Voucher errors at checkout | planned | 1 |
| [WEB-02](#web-02-one-order-per-checkout-attempt) | One order per checkout attempt | planned | 1 |
| [WEB-03](#web-03-loyalty-redemption) | Loyalty redemption | planned | 1 |
| [WEB-04](#web-04-refund-limit-details) | Refund limit details (admin) | planned | 1 |
| [WEB-05](#web-05-admin-order-and-voucher-rules) | Admin order and voucher rules | planned | 1 |
| [WEB-06](#web-06-shipping-weight) | Shipping weight | planned | 1 |
| [WEB-10](#web-10-product-qa) | Product Q&A | planned | 2 |
| [WEB-11](#web-11-helpful-votes-on-reviews) | Helpful votes on reviews | planned | 2 |
| [WEB-12](#web-12-saved-searches) | Saved searches | planned | 2 |
| [WEB-13](#web-13-search-suggestions-and-trending) | Search suggestions and trending | planned | 2 |
| [WEB-14](#web-14-answers-the-client-already-expects) | Answers the client already expects | planned | 2 |
| [WEB-20](#web-20-two-factor-sign-in-for-staff) | Two-factor sign-in for staff | planned | 3 |
| [WEB-21](#web-21-error-messages) | Error messages | planned | 3 |
| [WEB-22](#web-22-signed-in-devices) | Signed-in devices | planned | 3 |
| [WEB-23](#web-23-payment-proofs-for-staff) | Payment proofs (admin) | planned | 3 |
| [WEB-24](#web-24-account-data-and-deletion) | Account data and deletion | planned | 3 |
| [WEB-25](#web-25-cart-and-checkout-answers) | Cart and checkout answers | planned | 3 |
| [WEB-26](#web-26-current-prices-in-the-cart) | Current prices in the cart | planned | 4 |
| [WEB-27](#web-27-pages-for-long-admin-lists) | Pages for long admin lists (admin) | planned | 6 |
| [WEB-29](#web-29-review-moderation) | Review moderation (admin) | planned | 4 |
| [WEB-30](#web-30-product-images) | Product images (admin) | planned | 4 |
| [WEB-31](#web-31-search-facets-and-corrections) | Search facets and corrections | planned | 4 |
| [WEB-32](#web-32-low-stock-alerts) | Low-stock alerts (admin) | planned | 4 |
| [WEB-33](#web-33-bulk-order-status) | Bulk order status (admin) | planned | 4 |
| [WEB-34](#web-34-exports-and-pdf-reports) | Exports and PDF reports (admin) | planned | 4 |
| [WEB-35](#web-35-refund-progress-on-returns) | Refund progress on returns | planned | 4 |
| [WEB-36](#web-36-newsletter-confirmation-and-unsubscribe) | Newsletter confirmation and unsubscribe | planned | 4 |
| [WEB-37](#web-37-language-preference) | Language preference | planned | 4 |
| [WEB-38](#web-38-scheduled-promotions) | Scheduled promotions | planned | 4 |
| [WEB-39](#web-39-review-photos) | Review photos | planned | 4 |
| [WEB-40](#web-40-live-order-status) | Live order status | planned | 5 |
| [WEB-41](#web-41-live-support-chat) | Live support chat | planned | 5 |
| [WEB-42](#web-42-better-recommendations) | Better recommendations | planned | 5 |
| [WEB-43](#web-43-feature-flags-and-experiments) | Feature flags and experiments | planned | 5 |
| [WEB-44](#web-44-cart-reminders-and-alert-preferences) | Cart reminders and alert preferences | planned | 5 |
| [WEB-45](#web-45-loyalty-program-and-referrals) | Loyalty program and referrals | planned | 5 |
| [WEB-46](#web-46-bundles-and-quantity-pricing) | Bundles and quantity pricing | planned | 5 |
| [WEB-47](#web-47-storefront-configuration-and-branding) | Storefront configuration and branding | planned | 5 |
| [WEB-48](#web-48-money-that-staff-record-by-hand) | Money that staff record by hand (admin) | planned | 6 |
| [WEB-49](#web-49-account-limits-and-stores-by-subdomain) | Account limits and stores by subdomain | planned | 6 |

---

## Wave 1: money and stock

### WEB-01 Voucher errors at checkout

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `POST /checkout`, `POST /checkout/draft`
- **Role:** signed in
- **Flag:** none

`POST /checkout` refuses the order when the cart's voucher cannot be applied to
the lines being bought. Nothing is created and the cart is unchanged.

| Status | Code | When | `details` |
|---|---|---|---|
| 400 | `VOUCHER_INVALID` | The code does not exist in this store | `{"voucherCode"}` |
| 409 | `VOUCHER_NOT_APPLICABLE` | Not started, ended, below the minimum spend, or no eligible product | `{"voucherCode", "reason", "minSpend"?}` |
| 409 | `VOUCHER_USAGE_EXCEEDED` | The total or per-customer limit is reached | `{"voucherCode", "reason"}` |

`details.reason` is one of `NOT_STARTED`, `EXPIRED`, `MIN_SPEND`,
`NO_ELIGIBLE_ITEMS`, `USAGE_LIMIT`, `PER_USER_LIMIT`. In the draft, an unknown code
has the reason `NOT_FOUND`.

```json
{
  "error": {
    "code": "VOUCHER_NOT_APPLICABLE",
    "message": "belum memenuhi minimum belanja voucher; tambah barang atau hapus kode voucher",
    "details": { "voucherCode": "HEMAT10", "reason": "MIN_SPEND", "minSpend": 200000 }
  }
}
```

`POST /checkout/draft` still answers `201`. It gains a `voucher` object whenever
the cart has a voucher, so the review page can explain a missing discount before
the shopper places the order:

```json
{
  "data": {
    "totals": { "subtotal": 150000, "discount": 0, "tax": 0, "shipping": 18000, "total": 168000 },
    "voucher": {
      "code": "HEMAT10",
      "applied": false,
      "discount": 0,
      "error": { "code": "VOUCHER_NOT_APPLICABLE", "reason": "MIN_SPEND", "minSpend": 200000 }
    }
  }
}
```

When it applies: `{"code": "HEMAT10", "applied": true, "discount": 15000}`. The
key is absent when the cart has no voucher. `voucher.discount` is that of the voucher alone;
`totals.discount` also has the bundles (WEB-46).

`POST /carts/{id}/apply-voucher` keeps status `400` and answers `VOUCHER_INVALID`,
`VOUCHER_MIN_SPEND` or `VOUCHER_ALREADY_USED`, with the same `details.reason`.

**UI:** show the reason next to the discount line, offer "Remove voucher"
(`DELETE /carts/{id}/voucher`), and disable "Place order" while
`voucher.applied` is `false`. After a voucher error from `POST /checkout`,
refetch the draft.

### WEB-02 One order per checkout attempt

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `POST /checkout`
- **Role:** signed in
- **Flag:** `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY` (server side, off until the
  storefront sends keys)

Send an `Idempotency-Key` header with a new UUID for each checkout attempt.

```http
POST /api/v1/checkout
Authorization: Bearer <accessToken>
Idempotency-Key: 6f1c0a5e-6a3b-4a55-9d3f-0a1c8f7f1b11
```

| Status | Meaning |
|---|---|
| `201` | The order was created. |
| `200` with header `Idempotent-Replayed: true` | This key already created an order. The body is that order, in the same shape. |
| `422 IDEMPOTENCY_KEY_REUSED` | The key was used before with a different payload. |
| `400 IDEMPOTENCY_KEY_INVALID` | The key is longer than 200 characters or has characters outside printable ASCII. |
| `400 IDEMPOTENCY_KEY_REQUIRED` | No key, once the flag is on. |

A replay is answered even if the address, price or stock changed since, because
the order already exists. Its `status` is the order's current status.

A successful checkout removes the ordered lines and the voucher from the cart on
the server. Refetch the cart after `200` or `201`; do not rely on clearing local
state alone.

**UI:**

- Create one key when the shopper presses "Place order".
- Reuse the same key only when the outcome is unknown: network failure, timeout
  or a `5xx` answer. Then retry automatically once, or on the shopper's request.
- Create a new key after any `4xx` answer, and whenever the cart, address,
  shipping service, payment method or notes change.
- Treat `200` and `201` alike and go to the payment page of `data.orderId`.

### WEB-03 Loyalty redemption

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `POST /loyalty/redeem`
- **Role:** signed in
- **Flag:** none

Accepts an optional `Idempotency-Key` with the same rules as WEB-02. The key is
scoped to the customer and to this endpoint. The answer now includes the ledger
row the client schema already accepts:

```json
{
  "success": true,
  "message": "Reward redeemed successfully",
  "remaining_points": 700,
  "transaction": {
    "id": "0b6d...", "user_id": "7c1e...", "type": "redeemed", "points": -500, "balance": 700,
    "description": "Redeemed reward: voucher-10k",
    "reference_id": null, "reference_type": "promo", "created_at": "2026-12-27T08:00:00Z"
  }
}
```

Errors: `400 INVALID_REWARD`, `400 INSUFFICIENT_POINTS` (`details: {"required":
500, "available": 320}`), `404 NOT_FOUND`, `422 IDEMPOTENCY_KEY_REUSED`.

`GET /loyalty/profile` leaves out `next_tier_name` and `next_tier_threshold` in the
highest tier. In `GET /loyalty/transactions`, `reference_id` and `reference_type` are
`null` when a row refers to nothing, and `type` filters the list.

**UI:** send one key per press of "Redeem". Update the balance from
`remaining_points`.

### WEB-04 Refund limit details

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `POST /admin/returns/{returnId}/refund`
- **Role:** `refunds:write`
- **Flag:** none

A `409` caused by the refundable amount carries the numbers behind the decision:

```json
{
  "error": {
    "code": "REFUND_EXCEEDS_REFUNDABLE",
    "message": "refund exceeds the refundable amount",
    "details": { "requested": 150000, "refundable": 50000, "refunded": 0, "reserved": 100000 }
  }
}
```

`reserved` is the total of other refunds of the same payment that are still in
progress. The existing `409` codes of this endpoint do not change.

**UI:** when `reserved` is above 0, tell staff that another refund for this
payment is still in progress and offer a refresh.

### WEB-05 Admin order and voucher rules

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `PATCH /admin/orders/{id}/status`,
  `POST /admin/orders/{id}/confirm-payment`, `POST /admin/vouchers`,
  `PUT /admin/vouchers/{code}`
- **Role:** `orders:write`, `refunds:write`, `promotions:write`
- **Flag:** none

- Cancelling a paid order (`{"status": "CANCELLED"}`) returns its stock and flash
  sale quota, and the payment appears in `GET /admin/payments/refund-needed`. No
  refund is sent to the payment provider. Staff refund it by hand and then use
  `POST /admin/payments/{id}/mark-refunded`.
- In that list `orderStatus` can be any order status, and `amount` is what is still to
  be returned.
- `confirm-payment` answers `409 INVALID_STATE` when the payment is refunded or
  partly refunded, as it already does for an order that is not awaiting payment.
- Voucher create and update answer `400 VALIDATION_ERROR` with `details.field`:
  a percent voucher needs `percentBps` from 1 to 10000, a fixed voucher needs
  `value` above 0.
- A voucher without `perUserLimit` can be used once by each customer (`VOUCHER_PER_USER_LIMIT_DEFAULT`);
  `0` means without a limit. The form shows "Tanpa batas" for an empty field today.

- Cancelling an unpaid order now also ends its open payment: its status is `EXPIRED` (it stayed
  `PENDING`), and `failed` in the order of the customer (`pending` before).

- `GET /admin/orders` and `GET /admin/orders/{id}` have `paymentReversed`: `true` when the provider took
  the payment back, or somebody refunded all of it in the provider's dashboard. Such an order cannot be packed or shipped any more (`409 PAYMENT_REVERSED` from
  `PATCH /admin/orders/{id}/status` and `POST /admin/orders/{id}/shipment`), only cancelled.

**UI:** show `paymentReversed` as a warning in the list and on the order: nobody pays the customer. While the
order is `PAID` or `PACKED`, nothing may be sent, so offer to cancel it. One that was sent cannot be cancelled;
there it is only a hint for the books, so offer no button. It becomes `false` when staff record the refund on a return. Before cancelling a paid order, warn that the customer must be refunded by hand, unless
`paymentReversed` is `true`, and link to the refund list (WEB-48) afterwards. Validate the voucher form with
the same limits.

### WEB-06 Shipping weight

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `POST /carts/{id}/quote/shipping`, `POST /checkout/draft`,
  `/admin/products`, `/admin/products/{id}`
- **Role:** as today; `catalog:write` to edit
- **Flag:** none

Shipping is quoted from the weight of the cart lines.

- Admin product payloads and responses gain an optional `weightGram` (integer
  1 to 100000, or `null`) on the product and on each variant. A variant without
  a weight uses the product's; a product without one uses the store default. A cart
  where no line has a weight is quoted as one parcel of the store default.
- `POST /checkout/draft` gains `shippingOption.weightGram`: the weight used for
  the price.
- The quote endpoint keeps ignoring a client `weightGram`. Shipping quotes depend
  on the cart, so fetch them again after a quantity change. `409
  SHIPPING_COST_CHANGED` keeps its meaning.

**UI:** add a weight field in grams to the product and variant forms. Show the
total weight on the review page.

---

## Wave 2: contract fixes

### WEB-10 Product Q&A

- **State:** planned. **Built**, waits for its release.
- **Role:** see each row
- **Flag:** none

| Endpoint | Role |
|---|---|
| `GET /products/{id}/questions?page=1&limit=10&sort=recent` | public |
| `POST /products/{id}/questions` | signed in |
| `POST /products/{id}/questions/{questionId}/vote` | signed in |
| `POST /products/{id}/questions/{questionId}/answer` | staff with `support:write` or `catalog:write` |

`{id}` is the product id or slug. `sort` is `recent` (default), `popular` or
`unanswered`. `limit` is at most 50.

```json
{
  "data": [
    {
      "id": "5a0c...", "product_id": "91f2...", "user_id": "7c1e...", "tenant_id": "11aa...",
      "question": "Apakah garansinya resmi?",
      "answer": null, "answered_by": null, "answered_at": null,
      "status": "pending", "helpful_count": 3, "my_vote": null,
      "created_at": "2026-12-20T03:00:00Z", "updated_at": "2026-12-20T03:00:00Z"
    }
  ],
  "meta": { "page": 1, "limit": 10, "total": 1, "total_pages": 1 }
}
```

`my_vote` is `"up"` or `null`. It is filled in only when the request carries a
valid token.

Vote: `{"direction": "up"}` or `{"direction": "clear"}` (the older name `dir` is
also accepted). The answer is `{"helpfulCount": 4, "myVote": "up"}`; after
`clear`, `myVote` is `null`. Repeating a vote is harmless.

Answer: `{"answer": "Ya, garansi resmi 1 tahun."}` returns the question row.

Errors: `400 VALIDATION_ERROR` (question 10 to 500 characters, answer 10 to
1000), `401 UNAUTHORIZED`, `403 FORBIDDEN`, `404 NOT_FOUND` when the product or
question does not exist in this store or the question belongs to another product.

**UI:**

- Use the full paths above for voting and answering, in place of
  `/questions/{id}/vote` and `/questions/{id}/answer`.
- Map `helpful_count` and `my_vote` in `mapApiQuestionToQuestion`.
- Show "Answer" only when `permissions` from `GET /auth/me` contains
  `support:write` or `catalog:write`.
- `GET /questions/{id}` does not exist; use the list.
- Send the token with the list of questions when somebody is signed in: `my_vote` is `null` without it, so the button never
  looks pressed and a vote cannot be taken back. Ask guests to sign in before they vote.

### WEB-11 Helpful votes on reviews

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `POST /reviews/{id}/vote`
- **Role:** signed in
- **Flag:** none

Request `{"dir": "up"}` or `{"dir": "clear"}`. Answer:

```json
{ "helpfulCount": 12, "myVote": "up" }
```

One vote per customer and review. Repeating a vote is harmless. Errors: `400
VALIDATION_ERROR`, `401 UNAUTHORIZED`, `403 OWN_REVIEW` when voting on one's own
review, `404 NOT_FOUND`, `429 RATE_LIMIT_EXCEEDED`.

`GET /products/{id}/reviews` stays an array. Each row gains `helpful_count`
(integer) and `my_vote` (`"up"` or `null`, filled in with a valid token). The
endpoint also honours `sort`: `recent` (default), `rating` (highest first) or
`helpful`.

`POST /products/{id}/reviews` answers `409 REVIEW_EXISTS` for a second review of the
same product. `comment` is always text, empty when the customer wrote none.

**UI:** pass `requiresAuth: true` in `voteHelpful`, send the token when listing
reviews for a signed-in shopper, map the two new fields, and ask guests to sign
in when they press "Helpful".

### WEB-12 Saved searches

- **State:** planned. **Built**, waits for its release.
- **Role:** signed in
- **Flag:** none

These match `src/entities/search/api.ts`, including the answers without a `data`
envelope.

| Endpoint | Request | Answer |
|---|---|---|
| `GET /search/saved` | | `200` array of saved searches, newest first |
| `POST /search/saved` | `{"name", "filters", "alertEnabled"}` | `201` saved search |
| `DELETE /search/saved/{id}` | | `204` |
| `PATCH /search/saved/{id}/alert` | `{"alertEnabled": true}` | `200` saved search |

```json
{
  "id": "c3d1...",
  "name": "Sepatu lari di bawah 500rb",
  "filters": { "query": "sepatu lari", "brands": ["adira"], "priceRange": [0, 500000], "sortBy": "relevance" },
  "createdAt": "2026-12-27T08:00:00Z",
  "lastUsedAt": "2026-12-27T08:00:00Z",
  "alertEnabled": true
}
```

- `filters` is stored as sent, with the fields of `SearchFilters`. Alerts match
  on `query`, `categories` and `brands` (slugs), `priceRange` and `inStockOnly`.
- At most 50 saved searches per customer. `name` is 1 to 100 characters.
- With alerts on, new matching products create one notification per search and
  day, of type `saved_search.match`, in `GET /notifications`.

Errors: `400 VALIDATION_ERROR`, `404 NOT_FOUND`, `409 LIMIT_REACHED`
(`details: {"limit": 50}`).

The notification's `data` is `{"savedSearchId", "count", "products": [{"id", "slug",
"title"}]}` with at most 5 products.

An alert needs a search text, a category, a brand or a price: without one of them `alertEnabled: true` is
`400 VALIDATION_ERROR` with a message to show, because every new product would match.

**UI:** the buttons "Simpan" and "Notif" of `/products` work since this release, but no page shows what
they saved. Build one that lists the searches, deletes them and switches their alerts (the hooks exist in
`src/entities/search/hooks.ts`: `useSavedSearchesQuery`, `useDeleteSavedSearchMutation`,
`useToggleSavedSearchAlertMutation`); until then customers cannot stop an alert. Handle `409 LIMIT_REACHED`. Link a
`saved_search.match` notification to `/products` with the filters of `data.savedSearchId`.
Put the id of the user into the query key (`['search', 'saved', userId]`): signing out does not clear it, and the
next account in the same tab would see the searches of the one before.

### WEB-13 Search suggestions and trending

- **State:** planned. **Built**, waits for its release.
- **Role:** public; `recent` needs a sign-in
- **Flag:** none

| Endpoint | Answer |
|---|---|
| `GET /search/suggestions?q=sep&limit=10` | array of suggestions |
| `GET /search/trending?limit=10` | array of suggestions of type `query` |
| `GET /search/recent?limit=10` | the customer's own recent queries |
| `DELETE /search/recent` | `204`, forgets them |
| `POST /search/events` with `{"query"}` | `204`, records a search |

```json
[
  { "type": "query", "value": "sepatu lari", "label": "sepatu lari", "count": 42 },
  { "type": "category", "value": "sepatu", "label": "Sepatu", "count": 18 },
  { "type": "product", "value": "sepatu-lari-adira", "label": "Sepatu Lari Adira", "image": "https://..." }
]
```

- `value` is the query text, or the slug of the product, category or brand.
- `count` is the number of matching products for a category or brand, and the
  number of searches for a query. `count` and `image` are left out when unknown.
- `q` needs at least 2 characters; shorter values return `[]`. `limit` is 1 to 20.
- Only queries made by several different visitors appear in suggestions or
  trending.

**UI:** nothing shows these lists yet: the hooks in `src/entities/search/hooks.ts` have no user, and
`src/components/search-autocomplete.tsx` asks `GET /products`. Build them in there. For type `query`, search for `value`; for the
others, go to the product, category or brand. Send `POST /search/events` once from the
browser for each search a visitor makes (not for page or filter changes), with
`requiresAuth: true` when signed in, and ignore failures. Suggestions of type `query`,
trending and recent stay empty until the client sends it.

Sending them changes what the page `/account/searches` promises: "Searches are stored on this device only and are
never sent to the server" (`messages/en.json` and `messages/id.json`). Change both texts in the same release:
searches are sent to the shop, and those of a signed-in customer are kept for 180 days. Its button to clear them must
also call `DELETE /search/recent`. Put the id of the user into the query key `['search', 'recent']`.

### WEB-14 Answers the client already expects

- **State:** planned. **Built**, waits for its release.
- **Flag:** none

These endpoints now answer in the shape `toko/src` already parses. Three need a change of
the client; the others are here so that the mocks can follow.

- **`GET /carts`:** see below.
- **`GET /recommendations/personalized`:** `src/lib/api/services/catalog.ts` sends it without the
  token, so the shopper is never known. Use `requiresAuth: true` when signed in, and put the id of the user
  into the query key (`src/entities/catalog/hooks.ts`): the next account in the same tab would see the list otherwise.
- **`GET /favorites`:** the page `favorites` and the hearts (`src/entities/favorites/ui/FavToggle.tsx`) use
  `getGuestId()` as the user, also for a signed-in customer, and so show only what the browser remembers. Use
  `useFavoritesQuery(user?.id, isAuthenticated)` as `components/user-home.tsx` does, and the same id in
  `FavToggle`. `src/components/product-quick-view.tsx` passes `getGuestId()` to `FavToggle` as a prop, which wins:
  remove it there. Passing `isAuthenticated` alone is not enough: the key stays that of the guest, so nothing is
  asked again after the sign-in, and the next customer sees the favorites of the one before.

The answers:

- `POST /auth/refresh`: `{"data": {"accessToken": "..."}}`. The older top-level
  `accessToken` stays for now and will be removed later.
- `POST /carts/{id}/apply-voucher`: adds `valid`, `promo`, `appliedSubtotal` and
  `finalTotal` beside `data.discount`. `DELETE /carts/{id}/voucher` adds
  `valid: false`.
- `GET /orders/{orderId}/shipment`: the `Shipment` type with `tracking`.
  `estimatedDelivery` is a timestamp and is left out when unknown.
- `GET /favorites`: `[]` when empty; `image_url` is `""` without a picture.
- `GET /recommendations/personalized` recognises the signed-in shopper.
- `GET /carts?owner=me` with the token answers the cart of the signed-in shopper.
  Without `owner=me` it answers for `anonId` only, as today, also with a token. **UI:**
  use `owner=me` on every page load with a session and after every sign-in, and do not create a guest cart then.
  Today the stored `cartId` is replaced by a new guest cart after a reload, because the
  merge clears `anonId`: the shopper's cart looks empty although the server still has it.
  When the browser still has a guest cart with items, call `POST /carts/merge` first, or
  its items stay behind.
- `429` answers have the usual error body with `RATE_LIMIT_EXCEEDED` and
  `details.retryAfter` in seconds.

After the release, run `pnpm api:sync` and `pnpm api:generate`. Four generated types
change, so five checks in `conformance.ts` need an update: `CartItem` has the required
`baseUnitPrice`, `CheckoutRequest` the optional `expectedTotal`, `Address` may lack
`country`, `province`, `city` and `postalCode`, and `orderStatus` of
`AdminRefundNeededPayment` has more values; it also has the required `reversed` and `refundInProgress`, and the optional `reference`. `GET /payments/{orderId}/status` can answer
`PARTIALLY_REFUNDED`, which `src/entities/payment/schemas.ts` does not know yet.

---

## Wave 3: security

### WEB-20 Two-factor sign-in for staff

- **State:** planned. **Built**, waits for its release.
- **Role:** any staff member, for their own account
- **Flag:** `STAFF_2FA_ENABLED`

Two-factor sign-in is optional. Accounts that have not switched it on sign in
exactly as today.

| Endpoint | Request | Answer |
|---|---|---|
| `GET /auth/2fa` | | `{"data": {"enabled": false, "available": true, "recoveryCodesRemaining": 0}}` |
| `POST /auth/2fa/setup` | `{"password"}` | `{"data": {"secret": "JBSW...", "otpauthUrl": "otpauth://totp/...", "expiresAt": "..."}}` |
| `POST /auth/2fa/enable` | `{"code": "123456"}` | `{"data": {"enabled": true, "recoveryCodes": ["3xgt-jj53-u24d-uk6u", "..."]}}` |
| `POST /auth/2fa/recovery-codes` | `{"code": "123456"}` | `{"data": {"recoveryCodes": ["..."]}}` |
| `POST /auth/2fa/disable` | `{"password", "code"}` | `204` |
| `POST /auth/2fa/verify` | `{"challengeToken", "code"}` | the same answer and cookie as `POST /auth/login` |

When the account uses two-factor sign-in, `POST /auth/login` answers:

```json
{
  "error": {
    "code": "TWO_FACTOR_REQUIRED",
    "message": "two-factor code required",
    "details": { "challengeToken": "eyJ...", "expiresAt": "2026-12-27T08:05:00Z", "methods": ["totp", "recovery_code"] }
  }
}
```

with status `401`. In `verify` and `disable`, `code` accepts a six-digit code or a
recovery code. Every code works once.

Errors: `400 TWO_FACTOR_CODE_INVALID`, `400 PASSWORD_INVALID`, `401
TWO_FACTOR_CHALLENGE_EXPIRED` (sign in again), `403 FORBIDDEN` (setup by a customer), `409
EMAIL_NOT_VERIFIED` (setup before the address is confirmed),
`404 FEATURE_DISABLED` (hide the settings), `409 TWO_FACTOR_ALREADY_ENABLED`, `409
TWO_FACTOR_NOT_ENABLED`, `409 TWO_FACTOR_SETUP_REQUIRED` (start the setup again),
`429 RATE_LIMIT_EXCEEDED`.

**UI:** on `TWO_FACTOR_REQUIRED`, show a code form and call `verify`. Keep the
challenge token in memory only. In the profile of staff (today only `/account/profile` exists), show the QR code of
`otpauthUrl`, then the recovery codes once with a download button.

### WEB-22 Signed-in devices

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /auth/sessions`, `POST /auth/refresh`
- **Role:** signed in
- **Flag:** none

`GET /auth/sessions` lists only live sessions. `lastActive` is the last refresh and
`current` marks the caller's own session. `current` needs the refresh cookie, so
call it with `credentials: 'include'`.

A refresh cookie is exchanged once. The previous value answers for 30 more seconds
with the same next cookie, so parallel tabs and repeated requests work. A later use
of an old value ends the session with `401`.

**UI:** mark the current device and show "last active". No change is needed for
`POST /auth/refresh`.

### WEB-23 Payment proofs for staff

- **State:** planned. **Built**, waits for its release.
- **Role:** `orders:read`
- **Flag:** none

| Endpoint | Answer |
|---|---|
| `GET /admin/orders/{id}/payment-proofs` | `{"data": [{"id", "filename", "contentType", "size", "createdAt"}]}`, oldest first |
| `GET /admin/orders/{id}/payment-proofs/{proofId}` | the file |

The upload `POST /payments/{orderId}/proof` now accepts files up to the documented
5 MB (it stopped at 1 MB). It recognises the file by its content and answers `415
UNSUPPORTED_MEDIA_TYPE` for anything but an image or a PDF, and `409
PROOF_LIMIT_REACHED` when the order has 10 proofs or the customer sent 20 in 24 hours. The current storefront already
translates the `415`.

**UI:** on the admin order page list the proofs, next to the button "confirm payment", which has to be
built too (WEB-48). Load a
file with `fetch` and the token, then show it from a blob URL. `image/heic` files
have no preview in most browsers: offer the download.

### WEB-24 Account data and deletion

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /users/me/privacy`, `GET /users/me/data-export`, `DELETE /users/me`
- **Role:** signed in
- **Flag:** none

- `DELETE /users/me` can answer `409 ACCOUNT_HAS_OPEN_ORDERS` with `details`
  `{"orders": 1, "returns": 0}`, and `409 LAST_OWNER` for the only owner of a store.
- Until a customer saves a choice, `marketingEmails` and `analyticsTracking` are now
  `false`.
- The export has many more sections. `profile`, `orders` and `exportedAt` keep their
  fields. The file is still one JSON document to download.

**UI:** on `ACCOUNT_HAS_OPEN_ORDERS`, say that the account can be deleted once its
orders and returns are finished, with a link to the orders. Show the consent switches as
off for customers who have not chosen.

### WEB-25 Cart and checkout answers

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `/carts/{id}` and everything below it, `POST /checkout`, `POST /favorites`
- **Role:** as today
- **Flag:** none

A guest cart is used by its id, as before. A signed-in shopper's cart belongs to the
shopper:

| Status | Code | When |
|---|---|---|
| 401 | `UNAUTHORIZED` | items or quotes of a shopper's cart with a token that is no longer valid: refresh and repeat |
| 404 | `NOT_FOUND` | the cart belongs to somebody else or does not exist: forget the stored `cartId` and `anonId`, and create a new cart |
| 404 | `NOT_FOUND` | unknown product or variant (was `400`) |

`POST /checkout` answers `400 OUT_OF_STOCK` with `details` `{"productId", "slug"}` when
stock is missing, and `500` for a failure of the server (was `400`). `502 SHIPPING_ERROR` of the quote and
`502 SHIPPING_UNAVAILABLE` of the draft and the checkout have `details.retryable`: `false` means that the courier
does not take this parcel to the city (no service there, or too heavy), so show the message, which asks to check the address, and no button to try again. `POST /favorites`
answers `404` for a product that is not in the store.

A request without a token is served as today.

A line needs a variant to be ordered. `POST /carts/{id}/items` without a `variantId` now takes
the product's only variant. For a product with several it answers `400 VARIANT_REQUIRED`; before,
the line was added and the checkout refused it. Product cards, the quick view, flash sales,
"saved for later" and "order again" send no variant today.

**UI:** send the `variantId` wherever it is known: "order again" has `items[].variantId` of the
order, "saved for later" should keep that of the line. On `VARIANT_REQUIRED` let the shopper choose
on the product page. For a flash sale take the `campaignId` along and send it with the chosen
`variantId`; without it the line costs the normal price. When the refresh after a `401` fails, the session is over: forget the stored cart
id and create a guest cart. Send the token with `GET /carts/{id}`, `apply-voucher` and `DELETE voucher` as
well when the shopper is signed in (`requiresAuth: true`).

### WEB-26 Current prices in the cart

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /carts/{id}` and the cart writes, `POST /checkout/draft`, `POST /checkout`
- **Role:** as today
- **Flag:** none

A cart line used to keep the price it had when it was added. Now reading the cart and
the draft give every line its current price. A flash-sale line keeps the sale price
while the sale runs and has enough left; afterwards it becomes an ordinary line.

- The cart gains `priceChanges`: `[{"itemId", "productId", "variantId", "title", "from",
  "to"}]`, the lines that changed since the cart was last read. It is empty otherwise. The
  draft has it too. A change is listed once, by whichever of the two is read first.
- `POST /checkout` answers `409 PRICE_CHANGED` when a price rose after the shopper last
  saw the cart or the draft. Nothing is ordered. `details.items` has the shape of
  `priceChanges`. The same request is refused again until the cart or the draft was read.
  A lower price is charged without asking.
- `POST /checkout` takes an optional `expectedTotal`, the total on the review page. When
  the order would cost more, for example because a voucher was changed, it answers the same
  error with an empty `details.items` and the new total in `details.total`.

**UI:** show `priceChanges` as a notice in the cart. The storefront reads the cart several times for one page (header,
drawer, page, `AuthProvider.tsx`), and only the first answer lists a change. So collect them in the client by `itemId`, from every
answer of the cart and the draft, and show them until the shopper closes the notice. Do not render them from the latest answer. Send `totals.total` of the draft as
`expectedTotal`. On `PRICE_CHANGED`, load the draft
again, show the old and new prices, and let the shopper confirm.

### WEB-21 Error messages

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** all
- **Flag:** none

`5xx` answers carry a general `message` and `details.requestId`. The same id is in
the `X-Request-Id` header of every response, which scripts of the storefront may read.
Every refusal is JSON now, also `403 CSRF_FAILED` (its text still contains "csrf").

**UI:** except for `502 SHIPPING_ERROR` and `502 SHIPPING_UNAVAILABLE` with `retryable: false` (WEB-25), show a general translated message for `5xx` with the request id in small
print, so that support can look it up.

---

## Wave 4: product completeness

### WEB-30 Product images

- **State:** planned. **Built**, waits for its release.
- **Role:** `catalog:read` to list, `catalog:write` to change
- **Flag:** `MEDIA_STORAGE_ENABLED`

| Endpoint | Request | Answer |
|---|---|---|
| `GET /admin/products/{id}/images` | | `{"data": [ProductImage]}` in display order |
| `POST /admin/products/{id}/images` | multipart: `file`, `altText`?, `position`? | `201 {"data": ProductImage}` |
| `PATCH /admin/products/{id}/images/{imageId}` | `{"altText"?, "position"?}` | `200 {"data": ProductImage}` |
| `DELETE /admin/products/{id}/images/{imageId}` | | `204` |

```json
{
  "id": "aa10...",
  "url": "https://cdn.example.com/p/aa10/large.jpg",
  "altText": "Sepatu lari tampak samping",
  "position": 0,
  "width": 1600,
  "height": 1200,
  "variants": {
    "thumb": { "url": "https://cdn.example.com/p/aa10/thumb.jpg", "width": 320, "height": 240 },
    "medium": { "url": "https://cdn.example.com/p/aa10/medium.jpg", "width": 800, "height": 600 },
    "large": { "url": "https://cdn.example.com/p/aa10/large.jpg", "width": 1600, "height": 1200 }
  }
}
```

JPEG, PNG, WebP or GIF (first frame), at most 5 MB and 6000 pixels per side, at most
10 images per product. A picture with transparency is stored as PNG, any other as JPEG. The image at position 0 becomes the product thumbnail.

`GET /products/{slug}` keeps `images` as an array of URLs and gains
`imageDetails` with the `ProductImage` shape. External image URLs have
`variants: {}` and no width or height.

Errors: `400 VALIDATION_ERROR`, `409 LIMIT_REACHED`, `413 PAYLOAD_TOO_LARGE`,
`415 UNSUPPORTED_MEDIA_TYPE`, `503 STORAGE_UNAVAILABLE`.

`PATCH /admin/products/{id}` with `images` replaces the list, and `thumbnail` the picture in
lists. Leave both out of the product form once pictures are uploaded here, or saving the form
removes uploads.

The same form sends every variant with the stock and price it was opened with. Send
`stockBaseline`, the stock when the form was opened, next to `stock` in each variant. The
stock then stays when nobody changed it, and `409 STOCK_CHANGED` (`details: {"variantId",
"stock"}`) says that it changed while staff wanted to change it too: show the new number and ask
again. Without `stockBaseline` the server cannot tell an old number from a new one: a stock that
could be the one before orders took or gave back pieces is refused with the same error, and its message
tells staff what to enter. When the price of the product changes, the variants that cost the same
follow; leave `price` out of the variants staff did not edit. `409 PRICE_UNCLEAR` answers a form with
a new price for the product and for a variant, and the old price of the product for another variant.
A product can have 500 variants, images and specs. While large imports run, saving can answer `503
UNAVAILABLE` after 15 seconds; nothing is saved then.

**UI:** show the upload only while `features.mediaUploads` (WEB-47) is `true`; otherwise it
answers `503`. Add an upload area with drag to reorder and an alt text field. Prefer
`imageDetails` for `srcset` and `alt`, and fall back to `images`. Build the gallery from one of these only: `thumbnail` is a
smaller file of the first picture, and today's storefront puts it in front of them twice: in `src/lib/api/mappers/product.ts`, and with `galleryImages` in
`src/components/product-detail.tsx`. Allow the CDN
host in `next.config.mjs`.

### WEB-39 Review photos

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `POST /products/{id}/reviews`, `GET /products/{id}/reviews`
- **Role:** signed in to write, public to read
- **Flag:** `MEDIA_STORAGE_ENABLED`

The review form already sends `multipart/form-data` with `rating`, `comment` and
`photos`. This now works: up to 5 photos of at most 5 MB each. Every review has
`photos`, an array of URLs that is empty when there are none.

Errors: `400 VALIDATION_ERROR` (`details.field`), `413 PAYLOAD_TOO_LARGE`, `415
UNSUPPORTED_MEDIA_TYPE`, `503 STORAGE_UNAVAILABLE` (photos cannot be stored; the same
review without photos is accepted), `429 RATE_LIMIT_EXCEEDED` after 10 reviews with photos of a customer, or 50 from an
address, in a day (one without photos is still accepted).

**UI:** offer photos only while `features.mediaUploads` (WEB-47) is `true`. On `STORAGE_UNAVAILABLE`, keep the text and offer to send the review without
photos. Allow the CDN host in `next.config.mjs`.

### WEB-31 Search facets and corrections

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `GET /products?include=facets`
- **Role:** public
- **Flag:** none

`include=facets` already returns `facets` with product counts for categories,
brands, price buckets and stock. New:

- `category` and `brand` accept a comma-separated list of slugs; a product matches
  any of them.
- `meta.correctedQuery` appears with `meta.searchMode = "fuzzy"` and holds the
  closest known wording of the query.
- `minRating` (1 to 5) and `onSale=true` filter the list and the facets.
- The search also finds products by the names of their brand and category.

**UI:** `/products` asks for `include=facets` already. Allow several categories and brands
(`src/entities/search/lib/apiParams.ts` sends only one), drop `searchApi.getFacets`, the fallback of
`AdvancedFilterSidebar.tsx`, and show
"Showing results for ..." when `correctedQuery` is present. `GET /search` and
`GET /search/facets` are not planned; use `GET /products`.

### WEB-32 Low-stock alerts

- **State:** planned. **Built**, waits for its release.
- **Role:** staff with `inventory:read` receive them; `settings:write` to change
- **Flag:** none (off per store by default)

Settings key: `PATCH /admin/settings` with
`{"inventory": {"lowStockThreshold": 5, "lowStockAlerts": true}}`. `inventory` is replaced
as a whole: always send both.

When a variant falls to its threshold or below, staff get one notification of
type `inventory.low_stock` with `data: {"productId", "variantId", "sku", "stock",
"threshold"}`. Another follows only after the variant was restocked above the
threshold.

When more than 10 variants fall in the same check, for example right after a store
switched the alerts on, staff get one notification with `data: {"count": 37}`.

**UI:** add the switch next to the threshold, which is on `/admin/inventory`. Link the notification to
`/admin/inventory?stockStatus=low`.

### WEB-33 Bulk order status

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `POST /admin/orders/bulk/status`
- **Role:** `orders:write`
- **Flag:** none

Request `{"orderIds": ["...", "..."], "status": "PACKED"}` with 1 to 100 ids. Each
order is handled on its own with the rules of `PATCH /admin/orders/{id}/status`:

```json
{
  "data": {
    "updated": ["0d1a..."],
    "failed": [{ "orderId": "77fe...", "code": "INVALID_STATE", "message": "order cannot move to PACKED" }]
  }
}
```

The status is `200` even when some orders failed. `CANCELLED` works for unpaid orders only;
a paid one is listed in `failed` with `INVALID_STATE`.

**UI:** add checkboxes and a status action to the order list. List failures by
order number.

### WEB-34 Exports and PDF reports

- **State:** planned. **Built**, waits for its release.
- **Role:** as listed
- **Flag:** none

| Endpoint | Role | Formats |
|---|---|---|
| `GET /admin/customers/export` | `customers:read` | CSV |
| `GET /admin/inventory/export` | `inventory:read` | CSV |
| `GET /admin/reports/*` (the four existing reports) | `analytics:read` | JSON, `format=csv`, new: `format=pdf` |

Files are sent as attachments with `Content-Disposition`. Use `apiDownload`.

**UI:** add "Export" to customers and inventory, and "PDF" next to "CSV" on each
report.

### WEB-35 Refund progress on returns

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /returns`, `GET /returns/{returnId}`, `GET /admin/returns`
- **Role:** as today
- **Flag:** none

Each return gains `refund`, which is `null` until a refund starts:

```json
{ "refund": { "id": "9c1e...", "status": "PENDING", "amount": 150000, "currency": "IDR", "providerRef": "", "settled": false,
  "createdAt": "2026-12-27T08:00:00Z", "updatedAt": "2026-12-27T08:00:00Z" } }
```

`status` is `PENDING`, `SUCCEEDED` or `FAILED`. `GET /admin/returns` also accepts
`status`, `page` and `limit`, and returns `pagination`. Without `page` and
`limit` it still returns every row.

**UI:** show the refund step and amount on the customer's return page.

### WEB-27 Pages for long admin lists

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /admin/inventory`, `GET /admin/customers`, `GET /admin/support/tickets`,
  `GET /support/tickets`
- **Role:** as today
- **Flag:** none

These lists answer with every row (support tickets with the last 1000), which is slow and large in a store with many
products or customers. They now take `page` and `limit` (default 50, at most 200). With
one of them the answer is one page and has `meta: {"page", "limit", "total"}`. Without
both nothing changes.

- `q` searches the product title and SKU (inventory), or the name and email (customers).
- `status` filters tickets, for example `PENDING_AGENT`. An unknown one is
  `400 VALIDATION_ERROR`.

**UI:** ask for pages, and let the server search and filter instead of the browser. The support page
(`src/app/(admin)/admin/support/page.tsx`) loads the messages of every ticket in the list: load them when a ticket is
opened. Requests to `/admin` have a limit of 1200 a minute for one user.
Once this is live in the storefront, the full lists without `page` and `limit` can go.

### WEB-29 Review moderation

- **State:** planned. **Built**, waits for its release.
- **Role:** `support:read` to list, `support:write` to delete
- **Flag:** none

| Endpoint | Answer |
|---|---|
| `GET /admin/reviews?productId=&rating=&withPhotos=&page=&limit=` | `{"data": [AdminReview], "pagination"}`, newest first |
| `DELETE /admin/reviews/{id}` | `204` |
| `DELETE /admin/questions/{id}` | `204`: a product question with its answer |

`AdminReview` is `{"id", "rating", "comment", "photos", "helpfulCount", "createdAt",
"product": {"id", "title", "slug"}, "customer": {"id", "name"}}`.

**UI:** a list in the admin area with a filter for photos and low ratings, and a delete
button with a confirmation.

### WEB-36 Newsletter confirmation and unsubscribe

- **State:** planned. **Built**, waits for its release.
- **Role:** public
- **Flag:** `NEWSLETTER_DOUBLE_OPT_IN`

| Endpoint | Request | Answer |
|---|---|---|
| `POST /newsletter/subscribe` | `{"email", "locale"?}` | `200 {"data": {"message", "email", "status"}}` |
| `POST /newsletter/confirm` | `{"token"}` | `200 {"data": {"status": "SUBSCRIBED"}}` |
| `POST /newsletter/unsubscribe` | `{"token"}` | `200 {"data": {"status": "UNSUBSCRIBED"}}` |

With the flag on, `subscribe` answers `status: "PENDING"` and sends a confirmation
email. The answer is the same whether or not the address is already subscribed.
The email links to `{PUBLIC_BASE_URL}/newsletter/confirm?token=...`, and every
newsletter email links to `{PUBLIC_BASE_URL}/newsletter/unsubscribe?token=...`. With the
flag off no email links to these pages.

Both endpoints work whether the flag is on or off. A repeated `confirm` or `unsubscribe` with the
same token answers `200` again, so a second press of the button needs no special case.

Errors: `400 VALIDATION_ERROR`, `400 TOKEN_INVALID` (unknown, older than 7 days,
replaced by a newer link, or used before an unsubscribe), `429 RATE_LIMIT_EXCEEDED`.

**UI:** add the pages `/newsletter/confirm` and `/newsletter/unsubscribe`. Each
reads `token` and calls the endpoint when the visitor presses a button, because
mail scanners open links. For `PENDING`, tell the visitor to check their inbox.
The operator switches the flag on after these pages are released.

### WEB-37 Language preference

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `POST /auth/register`, `PATCH /users/me`, `GET /auth/me`
- **Role:** as today
- **Flag:** none

An optional `locale` (`"id"` or `"en"`, default `"id"`) decides the language of
transactional email. `GET /auth/me` returns it, and so does every other answer with a
user. Any other value is `400 VALIDATION_ERROR` with `details.field: "locale"`.

**UI:** send the current language at registration, and `PATCH /users/me` with
`{"locale": "en"}` when a signed-in shopper changes language.

### WEB-38 Scheduled promotions

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /flash-sales`, `GET /vouchers`, `/admin/flash-sales`
- **Role:** as today
- **Flag:** none

Flash sales and vouchers start and end at their set times without staff action.

- Each campaign in `GET /flash-sales` gains `phase`: `"upcoming"` or `"live"`. The
  answer gains `meta.serverTime`.
- The admin list and detail gain `phase`: `"draft"`, `"upcoming"`, `"live"` or
  `"ended"`. `status` keeps its values.

**UI:** decide the countdown and "Buy" state from `phase`, correct the countdown
with `meta.serverTime`, and refetch when it reaches zero.

---

## Wave 5: advanced features

### WEB-40 Live order status

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `GET /orders/{orderId}/events`
- **Role:** signed in, own order
- **Flag:** `ORDER_EVENTS_ENABLED`

A `text/event-stream` answer. The browser's `EventSource` cannot send the
`Authorization` header, so read the stream with `fetch`.

```text
retry: 5000

id: 1766822400000
event: order.snapshot
data: {"orderId":"0d1a...","status":"PAID","paymentStatus":"PAID","updatedAt":"2026-12-27T08:00:00Z"}

id: 1766822460000
event: order.updated
data: {"orderId":"0d1a...","status":"SHIPPED","paymentStatus":"PAID","updatedAt":"2026-12-27T08:01:00Z"}

: keep-alive
```

`order.snapshot` is always the first event, so nothing is lost on reconnect. A
comment line arrives at least every 25 seconds. The server ends the stream when
the order reaches a final state (`DELIVERED`, `CANCELLED`, `EXPIRED`), and after 15
minutes at most. `status` is in capitals here, and `paymentStatus` is `null` before the
first payment. Details: [realtime.md](contracts/realtime.md).

Errors: `401`, `404 NOT_FOUND`, `404 FEATURE_DISABLED`, `429 TOO_MANY_STREAMS`
(more than 5 per customer, or 25 from one address).

**UI:** use it on the order detail, tracking and payment pages. Reconnect after
`retry` milliseconds with a fresh token, unless the last status was final. On any error fall back to today's
polling.

### WEB-41 Live support chat

- **State:** planned. **Built**, waits for its release.
- **Role:** the ticket's customer, or staff with `support:read` and
  `support:write`
- **Flag:** `SUPPORT_CHAT_ENABLED`

| Endpoint | Purpose |
|---|---|
| `GET /support/tickets/{ticketId}/events` | customer stream |
| `GET /admin/support/tickets/{ticketId}/events` | staff stream |
| `POST /support/tickets/{ticketId}/read` | mark staff messages read, `204` |
| `POST /admin/support/tickets/{ticketId}/read` | mark customer messages read, `204` |

Messages are sent with the existing `POST .../messages` endpoints. The stream
works like WEB-40 and sends:

- `ticket.message` with a `SupportMessage`
  (`{id, ticketId, authorId, authorType, message, createdAt}`)
- `ticket.updated` with `{ticketId, status, updatedAt}`
- `ticket.read` with `{ticketId, readerType, readAt}`

Load the history first. Then open the stream with the header `Last-Event-ID` set to the
id of the last message you have, also on the first connection: the stream starts after
it, so no message is lost in between. Without the header it starts with new messages
only. Ticket lists have `unreadCount` and `lastMessageAt`, with the flag on or off.
Details: [realtime.md](contracts/realtime.md).

**UI:** append messages by `id` and ignore duplicates. Show unread badges. Without
the feature, keep the current refresh.

### WEB-42 Better recommendations

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** the four existing recommendation endpoints, and
  `POST /events/product-view`
- **Role:** public
- **Flag:** `RECOMMENDATIONS_V2_ENABLED`

Paths and shapes stay the same. Each product gains an optional `reason`:
`"co_purchase"` (in the same orders), `"browsing"` (looked at by the same visitors) or
`"popular"` (sold most). When there is not enough data the answer falls back to popular
products, so lists are not empty. A list is empty only for an unknown product or a store
without products.

| Endpoint | Reasons, in this order |
|---|---|
| `GET /products/{id}/frequently-bought-together` | `co_purchase`, `browsing`, `popular` |
| `GET /products/{id}/also-viewed` | `browsing`, `co_purchase`, `popular` |
| `GET /recommendations/personalized` | the same as the first, starting from the 10 products the customer looked at last; guests, and customers without `analyticsTracking`, get `popular` only |
| `GET /recommendations/trending` | `popular` |

One list can mix reasons. Products that are not in stock come last. A product is in a list
once, and never in its own list. `co_purchase` and `browsing` are counted again every hour, so
a new order or view does not show at once.

`POST /events/product-view` with `{"productId", "anonId"?}` answers `204`, also when
nothing is stored. `productId` is the id, not the slug. For a signed-in shopper the view is
stored only while the privacy preferences `analyticsTracking` and `dataProcessing` are on,
and `anonId` is ignored; switching one of them off deletes the stored views. For a guest,
send it only after the visitor accepted analytics. `anonId` is at most 128 characters, the
same for every visit of a guest; without it nothing is stored. With an expired token nothing
is stored either, so refresh the token first.

Errors: `400 VALIDATION_ERROR` (`details.field`), `404 FEATURE_DISABLED`,
`429 RATE_LIMIT_EXCEEDED` (more than 60 views a minute per customer, or per address of
guests).

**UI:** send one view event per product page visit when consent allows it, and
ignore failures. Choose the section title from `reason`, for example that of the first
product.

### WEB-43 Feature flags and experiments

- **State:** planned. **Built**, waits for its release.
- **Role:** public; `settings:read` and `settings:write` for admin
- **Flag:** `EXPERIMENTS_ENABLED`

| Endpoint | Purpose |
|---|---|
| `GET /features?anonId=...` | flags and assigned variants |
| `POST /experiments/{key}/exposure` | `{"variant", "anonId"?}` answers `204` |
| `GET /admin/features`, `PUT /admin/features/{key}` | manage flags |
| `GET /admin/experiments`, `PUT /admin/experiments/{key}` | manage experiments and read exposure counts |

```json
{
  "data": {
    "flags": { "new-product-card": true },
    "experiments": { "checkout-cta": { "variant": "b" } }
  }
}
```

The same visitor always gets the same variant: signed-in shoppers by account,
guests by `anonId` (at most 128 characters, the same one as in WEB-42). An experiment missing from
the answer means "use the default", a missing flag means `false`. Without a token and an `anonId`,
or with an expired token, only the flags that are the same for everybody are there.

A visitor counts once per experiment, so sending an exposure again is harmless. Only the
variant from `GET /features` is accepted. A guest who signs in can get another variant.

| Error of the exposure | When |
|---|---|
| `400 VALIDATION_ERROR` | no `variant`, or no `anonId` for a guest |
| `404 NOT_FOUND` | the experiment is not running (any more) |
| `409 VARIANT_MISMATCH` | the visitor has another variant: load `GET /features` again |
| `429 RATE_LIMIT_EXCEEDED` | more than 60 a minute |

Admin bodies: a flag is `{"enabled": true, "rolloutBps": 10000, "description"}`.
An experiment is `{"status": "draft" | "running" | "stopped", "description",
"variants": [{"key": "a", "weight": 50}, {"key": "b", "weight": 50}]}`. Everything but
`description` is required.

- Lists answer `{"data": [...]}`, a `PUT` `{"data": {...}}` with status `200` for new and
  existing keys. Both add `key` and `updatedAt`; an experiment also `createdAt`, and
  `exposures` in each variant.
- Keys, also of variants: at most 64 lower-case letters and digits, separated by `-`, `_` or `.`.
  They are public. 2 to 10 variants, weights 1 to 10000, `description` at most 500 characters.
  Otherwise `400 VALIDATION_ERROR` with `details.field`.
- `409 EXPERIMENT_LOCKED`: the variants (keys, weights and order) cannot change while the
  experiment is running, or once a visitor was counted. Status and description can. Offer
  "copy to a new key" instead.
- There is no delete: switch a flag off, or stop an experiment.

**UI:** load once per session and again after a sign-in or sign-out, and record an exposure when
the variant is first shown. For a guest, send it only after the visitor accepted analytics;
the API checks the preference of a customer itself. Ignore failed exposures.

### WEB-44 Cart reminders and alert preferences

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `GET /users/me/privacy`, `PUT /users/me/privacy`
- **Role:** signed in
- **Flag:** `CART_REMINDERS_ENABLED`

The preferences gain `cartReminders` (boolean, default `false`). Reminders are sent
only when it is on, for carts left with items for some hours, with a limit per
customer and week. `PUT` needs all the older preferences, and leaves `cartReminders` unchanged when it is missing.

A reminder follows four hours after the last change of the cart, once until the cart
changes again. It is an in-app notification, a push message (preference
`types.promo_updates`) and, for a confirmed address, an email.

Back-in-stock and price-drop alerts keep the `/alerts` endpoints and follow the
same weekly limit: above it an alert is only shown in the app. New notification type:
`cart.reminder` with `data: {"cartId", "topic"}`. The email also links to
`/account/privacy`, where the customer can switch it off.

**UI:** add the switch to privacy settings with a short explanation. Link the
notification and email to `/cart`.

### WEB-45 Loyalty program and referrals

- **State:** planned. **Built**, waits for its release.
- **Role:** see each row
- **Flag:** `LOYALTY_PROGRAM_ENABLED`, `REFERRALS_ENABLED`

| Endpoint | Role |
|---|---|
| `GET /loyalty/program` | public |
| `GET /loyalty/referral` | signed in |
| `GET /admin/loyalty/program`, `PUT /admin/loyalty/program` | `settings:read`, `settings:write` |

```json
{
  "data": {
    "enabled": true,
    "earning": { "pointsPerAmount": 1, "amount": 1000 },
    "tiers": [
      { "name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000 },
      { "name": "silver", "minLifetimePoints": 1000, "multiplierBps": 12500 }
    ],
    "rewards": [{ "id": "7ab0...", "name": "voucher-10k", "description": "Voucher Rp10.000", "pointsCost": 500 }]
  }
}
```

- A store without a saved program answers `enabled: false` with default rules.
  `description` can be `null`. `404 FEATURE_DISABLED` while the switch is off.
- The new endpoints are camelCase. `profile`, `transactions` and `redeem` stay
  snake_case.
- Tier names are `bronze`, `silver`, `gold` and `platinum`. A store can have fewer
  than four.
- Points are added some minutes after an order is delivered, and taken back when it is
  refunded. Both show in `GET /loyalty/transactions`: `earned` and `adjusted` with
  `reference_type: "order"`. The balance never goes below zero; points that were already
  spent are taken from the next ones.
- `GET /loyalty/profile` keeps its shape. While the store runs a program, the tier and
  the next threshold follow its rules, and a new customer gets an empty profile instead
  of `404`.

The admin endpoints use the same object with two more fields: `updatedAt` (`null` until
something is saved) and `referral`. They answer `404 FEATURE_DISABLED` also for a store
that may not run a program: hide the page then. `PUT` takes `enabled`, `earning`, `tiers` and
optionally `referral`, and replaces them:

```json
{
  "enabled": true,
  "earning": { "pointsPerAmount": 1, "amount": 1000 },
  "tiers": [{ "name": "bronze", "minLifetimePoints": 0, "multiplierBps": 10000 }],
  "referral": { "enabled": true, "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14, "limit": 20 }
}
```

A wrong value is `400 VALIDATION_ERROR` with `details.field`, for example
`tiers.1.minLifetimePoints`. The limits are in `openapi.yaml`.

`GET /loyalty/referral` answers:

```json
{
  "data": {
    "code": "K7MPQ2XA", "url": "https://.../register?ref=K7MPQ2XA",
    "rewardPoints": 250, "minOrderAmount": 50000, "holdDays": 14,
    "pending": 1, "rewarded": 3, "limit": 20
  }
}
```

It answers `404 FEATURE_DISABLED` also when this store gives no referral rewards: hide
the card then. `POST /auth/register` accepts an optional `referralCode`; a code that
does not work is ignored and the answer does not tell. The reward goes to the customer
who shared the code, `holdDays` after the delivery of the new customer's first order
with goods for at least `minOrderAmount`. `pending` also counts referrals that will not
be rewarded, so do not promise points for them.

New notification types: `loyalty_points_earned` (`data: {"orderId", "points"}`) and
`loyalty_referral_reward` (`data: {"points"}`).

**UI:** `TierProgressCard.tsx` counts the points to the next tier from `points`; use `lifetime_points`, which the tiers
follow and a redemption does not lower. Replace `TIER_BENEFITS` thresholds and `REWARD_CATALOG` costs with this
data, and send the reward's `id` as `reward_id`. The history then shows the reward's name.
Redeeming takes the points and records it; staff hand out the reward. No
endpoint lists the redeemed rewards for staff yet; customers see theirs in `GET
/loyalty/transactions`, so let them show it. The history of today's page crashes: `TransactionHistory.tsx` has a
`SelectItem` with an empty value; give it one, such as `all`. Keep `ref` from the URL until
registration. Add a "Share" card on the loyalty page that names the conditions, and a
settings page for staff.
Show the earning rules only while `enabled` is `true`: the feature switch is per
server, `enabled` is per store.

### WEB-46 Bundles and quantity pricing

- **State:** planned. **Built**, waits for its release.
- **Role:** public to read, `promotions:read` and `promotions:write` for admin
- **Flag:** `BUNDLES_ENABLED`, `QUANTITY_PRICING_ENABLED`

`GET /products/{slug}` gains:

```json
{
  "priceTiers": [{ "minQty": 3, "unitPrice": 95000 }, { "minQty": 10, "unitPrice": 90000 }],
  "bundles": [
    {
      "id": "be01...", "name": "Paket Lari", "price": 450000, "savings": 50000,
      "items": [{ "productId": "91f2...", "variantId": "33c0...", "title": "Sepatu Lari Adira", "slug": "sepatu-lari-adira",
                  "qty": 1, "unitPrice": 350000, "thumbnail": null }]
    }
  ]
}
```

- Both lists are always there, and empty while their feature is off. `bundles` has only
  bundles that can be bought now.
- Quantity prices are applied by the server: the cart line's `unitPrice` is the
  price for its quantity, and the line gains `baseUnitPrice`, the normal price of one
  piece. Each cart line counts on its own. A variant that costs less than the quantity
  price keeps its price, and a flash-sale line has the sale price.
- `POST /carts/{id}/bundles` with `{"bundleId", "qty": 1}` adds every item of the
  bundle and returns the cart. The cart gains
  `bundles: [{"bundleId", "name", "qty", "discount"}]` and
  `pricing.bundleDiscount`, which is part of `pricing.discount`. `qty` is the number of
  complete sets the cart has now. Removing one of its items ends the bundle price, and
  adding it again brings it back. A voucher applies to what the bundles leave.
- The draft has the same `bundles`. `409 PRICE_CHANGED` (WEB-26) also comes when a bundle
  saves less than shown, for example because it ended: then `details.bundles` has
  `[{"bundleId", "name", "from", "to"}]`, its discount before and now.
- Orders show the bundle discount in `pricing.discount`.

Admin: `GET`/`POST /admin/bundles`, `GET`/`PATCH`/`DELETE /admin/bundles/{id}`, and
`GET`/`PUT /admin/products/{id}/price-tiers` with `{"tiers": [{"minQty", "unitPrice"}]}`. A
bundle is `{"name", "price", "active", "startsAt", "endsAt", "items": [{"variantId", "qty"}]}`
with 2 to 10 different variants, and `price` must be lower than the sum of the items.
Rules and errors: [promotions.md](contracts/promotions.md).

Errors: `404 NOT_FOUND`, `409 BUNDLE_UNAVAILABLE`, `409 OUT_OF_STOCK`.

**UI:** show the tier table and bundle cards on the product page. Always show the
prices returned by the cart and the draft.

### WEB-47 Storefront configuration and branding

- **State:** planned. **Built**, waits for its release.
- **Endpoint:** `GET /storefront/config`
- **Role:** public
- **Flag:** none

```json
{
  "data": {
    "tenant": { "id": "11aa...", "slug": "default", "name": "Toko Kios" },
    "branding": { "logoUrl": null, "faviconUrl": null, "primaryColor": "#2563eb", "tagline": null },
    "contact": { "email": null, "phone": null, "whatsapp": null, "address": null },
    "social": { "instagram": null, "facebook": null, "tiktok": null },
    "locale": { "default": "id", "currency": "IDR" },
    "features": {
      "orderEvents": false, "supportChat": false, "recommendationsV2": false,
      "experiments": false, "cartReminders": false, "loyaltyProgram": false,
      "referrals": false, "bundles": false, "quantityPricing": false,
      "newsletterDoubleOptIn": false, "staffTwoFactor": false, "mediaUploads": false
    }
  }
}
```

Cached for 60 seconds. Staff edit `branding`, `contact` and `social` with the
existing `PATCH /admin/settings` under keys of the same names. Colours are
`#rrggbb`; links must be `https`. Invalid values return `400 VALIDATION_ERROR`.
A key is replaced as a whole and takes no other fields. `contact.email`, `contact.phone`
and the name fall back to `contactEmail`, `contactPhone` and `storeName` of today's
settings page.
Unknown features must be read as `false`.

**UI:** load it in the root layout on the server, use the values with today's
constants as the fallback, and use `features` to show or hide Wave 5 features.
Cache it there for 60 seconds (`next: { revalidate: 60 }`): without that every page render of
the server is one more request from one address, and guests of one address have a limit (OP-28).

### WEB-48 Money that staff record by hand

- **State:** planned. **Built**, waits for its release.
- **Endpoints:** `POST /admin/orders/{id}/confirm-payment`, `POST
  /admin/returns/{returnId}/refund`, `GET /admin/reports/conversion`
- **Role:** `refunds:write` for the first two, `analytics:read` for the report
- **Flag:** none

Both requests take an optional `method`. Today's requests keep working without it.

| Request | `method` | Meaning |
|---|---|---|
| `confirm-payment` | `transfer` (default) | the money arrived on the bank account; the open payment link is closed |
| | `gateway` | the payment provider has the money but its callback is missing |
| `refund` | `gateway` (default) | through the payment provider. `409 REFUND_UNSUPPORTED` when it cannot, for example for a bank transfer |
| | `manual` | staff already paid the customer back; nothing is sent to a provider |

With `gateway`, an order that has several payments at the provider answers `409
PAYMENT_AMBIGUOUS` with `details.payments` (`paymentId`, `provider`, `reference`, `status`,
`createdAt`). Let staff choose the one that was paid and send it as `paymentId`.

A provider can give up a refund days after it accepted it. The return is then `APPROVED` again
(`CANCELLED` when the order has another open return), its refund `FAILED`, and staff with `refunds:write` get a notification of type `refund.failed` with
`data: {"returnId", "adminOrderId", "refundId", "amount", "code"}`. Link it to the return.

An order that was refunded in full before it was packed cannot be packed any more: `409
ORDER_REFUNDED` from `PATCH /admin/orders/{id}/status` and `POST /admin/orders/{id}/shipment`. While a refund is
not finished the answer is `409 REFUND_IN_PROGRESS`: show the message.
Offer to cancel it, which returns its stock. A `PACKED` order can be cancelled too once it was
refunded in full or the provider took its payment back.

Two more notifications for staff with `refunds:write`: `payment.proof_uploaded` (`data:
{"adminOrderId", "orderNumber"}`), the first transfer proof of an order, and `payment.reversed`
(`data: {"adminOrderId", "orderNumber", "paymentId"}`), a captured payment the provider took back, or a part of it, or that somebody refunded in the
provider's dashboard. Show the text of the notification: it says what
to do. Only `paymentReversed` of the order tells whether it is blocked.
Link both to the order in the admin area: `/admin/orders` has no page for one order and reads nothing from its address, so
let it take a parameter first, for example for its search, with `data.orderNumber`. The key is not `orderId`, because
`src/entities/notifications/href.ts` turns that into the customer's order page, which staff cannot
open; until it knows the new key it opens the list.

Each payment of `GET /admin/payments/refund-needed` has `reversed`. `true` means that the provider took the
money back already, or that it pays for goods that were sent: say "do not pay the customer" instead of "refund by hand", and offer `mark-refunded` only.
The payments in `GET /admin/payments/refund-needed` have a `reference`, the id in the provider's dashboard: show it, since
an order that was paid twice has two. With `refundInProgress` offer neither, and link to the returns: wait until the refund is
repeated, the goods are received or the return is rejected. The refund of a
return answers `409 REFUNDED_OUTSIDE` when a part was refunded in the dashboard and `method`, or the `amount` with
`manual`, is missing. The refund of a return answers `409 PAYMENT_REVERSED` when the provider took the whole payment back, or
somebody refunded all of it in the dashboard; show its message, and offer to reject the
return or, after a refund in the provider's dashboard, to record it (`{"method": "manual"}` without an `amount`).

The conversion report has `expiredOrders`: orders that were never paid in time. They
used to be missing; `cancelledOrders` are the cancelled ones only.

**UI:** neither dialog exists today: the admin area never calls `confirm-payment`, and the refund is a
button that sends no body. Build both, for staff with `refunds:write`. "Confirm payment" belongs to an
order in `PENDING_PAYMENT` and sends `{"method", "note", "paymentId"}`, all optional: ask how the money came, with the
default selected. "Refund" sends `{"method", "amount", "reason"}`, all optional. Send no `method` until staff chose one, because
only then the server can ask: after `REFUND_UNSUPPORTED` offer `manual`; after `REFUNDED_OUTSIDE` ask whether to record
the refund from the dashboard (`manual`, with the `amount` that was refunded there) or to refund more (`gateway`, with an `amount`). Tell them before a `manual` refund that the shop sends no money.

### WEB-49 Account limits and stores by subdomain

- **State:** planned. **Built**, waits for its release.
- **Role:** as today
- **Flag:** none

- `POST /auth/register`, `/auth/password/forgot` and `/auth/email/resend` can answer
  `429 RATE_LIMIT_EXCEEDED` with `Retry-After`. At most five mails of each kind an hour go to one address.
- Registration now sends the mail that confirms the address. `/verify-email` posts its token again after
  every success, because its effect depends on `refreshUser`, which changes each time. The API stops
  this for a signed-in browser with `409 EMAIL_ALREADY_VERIFIED`, whose message says that the address is
  confirmed. **UI:** post the token once, and show both answers as a success.
- `POST /auth/2fa/setup` answers `409 EMAIL_NOT_VERIFIED` until the address is confirmed.
- A password has 8 to 200 characters, the subject of a support ticket at most 200 and a message
  at most 10000. A name of an account has at most 200, a phone number 50 and each text of an address
  500, and an account at most 100 addresses (`409 LIMIT_REACHED`).
- `POST /onboarding` is for platform administrators (`403 FORBIDDEN`), unless the server has
  `STORE_SIGNUP_ENABLED=true`. It takes a name of at most 100 characters and answers `409
  LIMIT_REACHED` for an account that owns ten stores.
- `POST /carts/{id}/quote/shipping`, `POST /checkout/draft` and `POST /checkout` together answer
  `429` after 30 requests of one customer in a minute, or after 200 different parcels or cities in a day,
  which the courier service has to answer; `details.retryAfter` has the seconds. An upload answers
  `429` while eight others from the same address are under way. Answers of more than 256 KB count, too.
- The messages of a support ticket are its last 200, or fewer when they are very long. The reason and
  the notes of a return have at most 2000 characters each.
- A stock is at most 1,000,000,000 (`400`, in bulk changes `422 OUT_OF_RANGE`; there a number like a barcode is
  `400` for the whole request).
- `q` of `GET /products` counts with its first 16 words.
- The return form and the form for a support ticket can send the number of the order (`ORD-...`), which is what
  they ask for, as well as its id. An unknown one is `404` (was `400`).
- A voucher code can be typed in small letters.
- `GET /payments/{orderId}/status` answers `REFUNDED` also for a cancelled order whose payment the provider took
  back: the customer has the money already. While the store still has a second payment of the order it is `REFUND_PENDING`. **UI:** `PaymentStatusWatcher.tsx` treats it as a failed payment and asks to try
  again: say that the money was returned instead.
- `GET /payments/{orderId}/instructions` answers `409 INVALID_STATE` for an order that does not wait for a payment. The
  page hides the panel then, as it does today for any error.
- Signing in is limited to 60 in five minutes from one address, and to ten failed ones.
- With Xendit, customers come back to `/checkout/success?orderId=` or `/checkout/failed?orderId=`: keep these pages.
- An order has `payment.expiryAt`. The countdown on the page `order/confirmation` reads `payment.paymentExpiry`,
  which no answer has, so it never shows.
- A customer can have 200 product alerts in a store (`409 LIMIT_REACHED` from `POST /alerts`), and gets at most ten
  alert mails in a week; the app shows all of them.
- `POST /checkout` and `POST /payments/{orderId}/proof` answer `429` after 400 orders and 100 proofs from one
  address in a day, over all its accounts, and shipping quotes after 600 that the courier service had to answer. So do `POST /search/saved` after 300, and tickets, messages, questions and
  reviews after 600 together.
- `POST /payments/intent` answers `409 ORDER_NOT_PAYABLE` from two hours after the checkout on, when the last payment
  link has expired, and `409 PROOF_UNDER_REVIEW` instead when a transfer proof is being checked. Keep the second code out of
  `PAYMENT_INTENT_CONFLICT_KEYS` in `src/entities/payment/api/hooks.tsx`: its message asks to wait, and a link to the cart
  would lead to a second order.  The checkout answers without a payment link then, when it is
  repeated with the same key.
- The audit log (`GET /admin/audit-logs`) has the pattern of the route in `action` (`PATCH /api/v1/admin/orders/{id}/status`)
  and the id in `resourceId`; `path` has both. The filter `action` finds a part of the action or of the path.
- An address can be sent to `POST /newsletter/subscribe` five times a day, then the answer is `429`.
- A cart has at most 100 lines: `409 CART_FULL` from `POST /carts/{id}/items` and `/bundles`, and from the
  checkout for an older cart. `POST /checkout` answers `409 TOO_MANY_ORDERS` after 20 orders in 24 hours.
  **UI:** show both messages.
- `GET /users/me/data-export` answers `429` after five in an hour, and `503` while others run. `incomplete`
  names the sections that were cut because they are longer than 20,000 entries or 5 MB (support tickets 3 MB of messages); it is empty for
  everybody who only shops.
- `POST /products/{id}/reviews` answers `429` after 60 reviews, questions and support messages in an hour.
- Of one address, 4 requests run at once; the next 100 wait. The server of the storefront does not, once it
  is in `RATE_LIMIT_EXEMPT_ADDRESSES` (OP-28).
- Without `page`, the support tickets are the last 1000. The favorites are the last 1000, the sessions the
  last 100.
- `DELETE /users/me` answers `409 ACCOUNT_HAS_OPEN_ORDERS` also while the money of a cancelled
  order was not returned.
- `POST /auth/logout/all` and a password reset delete the push subscriptions of the account, while
  `enabled` of `GET /push/preferences` stays. **UI:** after a sign-in send `POST /push/subscription`
  again when the browser still has a subscription, and base the switch on that too. The body the
  storefront sends today (`{"subscription": {"endpoint", "keys"}}`) was refused; now it works, as
  `{"endpoint", "keys"}` does. A customer who never chose gets `enabled: true`, so today's switch is on
  and nobody is ever asked: subscribe when the browser has no subscription, whatever `enabled` says. No answer has an
`endpoint`, so "registered" and the test button come from the browser's own subscription as well. Subscribing does not
change `enabled`, so switching on sends `PATCH /push/preferences` with `{"enabled": true}`, too. Before signing out send
`DELETE /push/subscription?endpoint=`, and subscribe again after a sign-in only when the same account had subscribed in
this browser: otherwise the next person at it gets pushes about orders. A browser belongs to the account that subscribed
last. The
  kinds a customer can switch are `types.order_update`, `types.promo_updates` and `types.stock_updates`;
  the other switches of the page do nothing and have to go.
- A link to reset a password works once. A new password ends the other
  reset links.
- `POST /checkout` answers `409 TOO_MANY_UNPAID_ORDERS` (`details: {"unpaid": 5}`) for a customer
  with five unpaid orders: those of the last three days, and older ones that can still be paid or have a
  new transfer proof. **UI:** show the message with a link to the orders.
- `POST /auth/register` answers `400 VALIDATION_ERROR` for something that is not an address.
- Somebody who is made staff for the first time is signed out everywhere and gets a mail with a link
  to `/reset-password`; the old password no longer works. Whoever chose a password through such a
  link before keeps it. **UI:** say so after `POST /admin/staff`.
- Endpoints that need a signed-in customer refuse access tokens from before a password reset (`401`), like
  expired ones. The cart takes them until they expire.
- Support tickets, their messages and product questions together: at most 60 of one customer in an hour, then
  `429`. Newsletter subscriptions answer `429` when the shop has sent 500 mails to new addresses in an hour.
- `POST /admin/staff` answers `409 EMAIL_NOT_VERIFIED` for a user who has not confirmed the
  mail address. **UI:** ask them to confirm it first.
- `PATCH /push/preferences` changes only the values that are sent.
- `GET /orders/{orderId}`: `shipping.service` and `shipping.shippedAt` are filled.
  `voucher.discount` is that of the voucher alone.
- `PUT /admin/vouchers/{code}` keeps `productIds`, `categoryIds` and `brandIds` when they are
  missing; `[]` removes them. **UI:** show them in the form, because staff cannot see today that a
  voucher is limited. A voucher that was used answers `409` to `DELETE`.
- `GET /admin/webhook-deliveries?status=` knows `PENDING`, `DELIVERING`, `DELIVERED`, `FAILED` and
  `DLQ`. `SUCCESS` and `DEAD`, which today's page sends, are read as `DELIVERED` and `DLQ` and
  will be removed; any other value is `400`. **UI:** send the new names.
- Related products have `stock`, `rating` and `reviewCount`.
- A browser can read `X-RateLimit-Limit`, `-Remaining` and `-Reset`.
- Without `X-Tenant-ID`, the subdomain of the API host selects the store by its slug. The
  header still wins. No change is needed.
