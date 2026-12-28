# Search

> **Last Updated:** 2026-12-27

The product search itself is `GET /api/v1/products?q=...` ([catalog.md](catalog.md)). The endpoints here help a visitor to write a query, and remember searches. All of them are scoped to the store. Lists are plain arrays without a `data` envelope, as the storefront reads them.

## 1. Suggestions, trending and recent

| Endpoint | Access | Answer |
|---|---|---|
| `GET /api/v1/search/suggestions?q=sep&limit=10` | public | popular queries, then categories, brands and products that match |
| `GET /api/v1/search/trending?limit=10` | public | the queries most visitors made in the last 30 days, up to a minute old |
| `GET /api/v1/search/recent?limit=10` | customer | the customer's own latest queries |
| `DELETE /api/v1/search/recent` | customer | `204`, forgets them |

```json
[
  { "type": "query", "value": "sepatu lari", "label": "sepatu lari", "count": 42 },
  { "type": "category", "value": "sepatu", "label": "Sepatu", "count": 18 },
  { "type": "product", "value": "sepatu-lari-adira", "label": "Sepatu Lari Adira", "image": "https://..." }
]
```

`value` is the query text, or the slug of the product, category or brand. `count` is the number of searches of a query, or of published products of a category or brand. `limit` is 1 to 20 (default 10). Text shorter than 2 or longer than 100 characters gives `[]`.

## 2. Recording a search

```http
POST /api/v1/search/events
```

**Request:** `{"query": "sepatu lari"}` → `204 No Content`

The storefront sends it once per search a visitor makes, with the token when the visitor is signed in. The text is compared in lower case with single spaces; a text shorter than 2 or longer than 100 characters is ignored.

- Only the first 200 searches of a visitor in a day are remembered (`RATE_LIMIT_SEARCH_EVENT`), and 1000 of one address; the answer to more is `204`, too.
- With a token, the query joins the customer's recent queries (kept for 180 days, exported and deleted with the account).
- A query that matches at least one product counts towards suggestions and trending, with its letters and digits only (`t-shirt` as `t shirt`). That of a signed-in customer counts only with the consent in the [privacy preferences](privacy.md#preferences). It is shown only after 3 different visitors made it. Visitors are told apart by a keyed hash that is deleted after 30 days.

## 3. Saved searches

| Endpoint | Request | Answer |
|---|---|---|
| `GET /api/v1/search/saved` | | `200`, newest first |
| `POST /api/v1/search/saved` | `{"name", "filters", "alertEnabled"}` | `201` |
| `DELETE /api/v1/search/saved/{id}` | | `204` |
| `PATCH /api/v1/search/saved/{id}/alert` | `{"alertEnabled": true}` | `200` |

`name` has 1 to 100 characters. `filters` is the storefront's filter state, stored and returned as sent (at most 4 KB). A customer can save 50 searches per store.

An alert needs a text, a category, a brand or a price in the filters; without one every new product would match, and the
answer is `400 VALIDATION_ERROR` with a message for the customer.

**Errors:** `400 VALIDATION_ERROR` (`details.field`), `404 NOT_FOUND`, `409 LIMIT_REACHED` (`details.limit`).

### Alerts

The worker job `search_alerts` (every `JOB_SEARCH_ALERTS_INTERVAL_SEC`, default 900) looks for products that became visible since the last look and match `query`, `categories`, `brands`, `priceRange` and `inStockOnly`. Matches give one in-app notification per search and day; the rest is collected for the next one. A range that ends at 10,000,000 has no upper limit, like the storefront's price slider.

```json
{
  "type": "saved_search.match",
  "title": "Produk baru untuk pencarian \"Sepatu\"",
  "body": "Sepatu Lari Adira dan 2 produk lainnya",
  "data": { "savedSearchId": "uuid", "count": 3, "products": [{ "id": "uuid", "slug": "sepatu-lari-adira", "title": "Sepatu Lari Adira" }] }
}
```
