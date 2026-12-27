# Catalog Endpoints

> **Last Updated:** 2026-08-07

## 2.1 List Categories

```http
GET /api/v1/categories
```

**Query Parameters:**

- `page` (integer): Page number (default: 1)
- `limit` (integer): Items per page (default: 20, max: 100)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "name": "Electronics",
      "slug": "electronics",
      "parentId": null
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 10
  }
}
```

Returns all categories with parent linkage.

---

## 2.2 List Brands

```http
GET /api/v1/brands
```

**Query Parameters:**

- `page` (integer): Page number (default: 1)
- `limit` (integer): Items per page (default: 20, max: 100)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "name": "Samsung",
      "slug": "samsung"
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 10
  }
}
```

Returns all brands sorted by name.

---

## 2.3 List Products

```http
GET /api/v1/products?q=&category=&brand=&minRating=&onSale=&minPrice=&maxPrice=&inStock=&sort=&include=&page=1&limit=20
```

**Query Parameters:**

- `q` (string): Search query (websearch syntax: words are ANDed, `"phrase"`, `-exclude`). Matches title, brand name, category names and description (in this order of weight) with the `simple` text-search config (case-insensitive, no English stemming, so Indonesian words match as typed). Leading/trailing whitespace is trimmed; at most **200 characters** (Unicode code points) after trimming, longer values return `400 BAD_REQUEST` with `error.details.field = "q"`. If nothing matches and `q` has **3 to 64 characters**, the API retries with typo-tolerant trigram matching on the title (for example `spatu` finds `Sepatu Lari`); see `meta.searchMode`. Queries of 65-200 characters get full-text matching only (no fuzzy fallback, no suggestions). The fuzzy pass and suggestions run under a short server-side time limit (500 ms per statement); if it is exceeded the API returns the empty full-text result (`searchMode: "fts"`, no `suggestions`) instead of an error.
- `category` (string): Category slugs separated by commas, at most 20; a product matches any of them
- `brand` (string): Brand slugs separated by commas, at most 20; a product matches any of them
- `minRating` (number, 1 to 5): Lowest average rating; products without a review do not match
- `onSale` (boolean): With `true`, only products below their former price or in a running flash sale
- `minPrice` (integer): Minimum price filter
- `maxPrice` (integer): Maximum price filter
- `inStock` (boolean): Filter by stock availability
- `sort` (string): Sort order: `price:asc`, `price:desc`, `title:asc`, `title:desc`, `popularity:desc`, `rating:desc` (`popularity` and `rating` are accepted as aliases of the `:desc` forms). Unknown values fall back to the default order: relevance when `q` is set, otherwise newest first.
  - `popularity:desc`: units sold in this tenant's paid orders (statuses `PAID`, `PACKED`, `SHIPPED`, `OUT_FOR_DELIVERY`, `DELIVERED`; cancelled orders do not count). The worker recomputes it every `PRODUCT_SALES_REFRESH_SEC` (default 300 s), so a fresh sale can take a few minutes to affect the order. Products with no sales come last, newest first.
  - `rating:desc`: average review rating, ties broken by review count; unrated products come last.
- `include` (string): Comma-separated extras. Only `facets` is recognised; any other token returns `400 BAD_REQUEST` with `error.details.field = "include"`. Empty tokens (`include=facets,`) are ignored.
- `page` (integer): Page number (default: 1)
- `limit` (integer): Items per page (default: 20, max: 100)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "Samsung Galaxy S24",
      "slug": "samsung-galaxy-s24",
      "price": 12000000,
      "compareAt": 13000000,
      "inStock": true,
      "stock": 42,
      "thumbnail": "https://cdn.toko.com/products/s24.jpg",
      "badges": ["New", "Best Seller"],
      "categoryId": "uuid",
      "categoryName": "Smartphones",
      "brandId": "uuid",
      "brandName": "Samsung",
      "rating": 4.8,
      "reviewCount": 128
    }
  ],
  "pagination": {
    "page": 1,
    "perPage": 20,
    "totalItems": 150
  }
}
```

**Additive search fields.** `meta` is present only when `q` is non-empty, and `facets` only when `include=facets` is sent. Clients that send neither get exactly the response above.

```json
{
  "data": [ ... ],
  "pagination": { "page": 1, "perPage": 20, "totalItems": 0 },
  "meta": {
    "searchMode": "fts",
    "suggestions": [
      { "title": "Sepatu Lari Nike Pegasus", "slug": "sepatu-lari-nike-pegasus" }
    ]
  },
  "facets": {
    "categories": [ { "id": "uuid", "name": "Sepatu", "slug": "sepatu", "count": 12 } ],
    "brands": [ { "id": "uuid", "name": "Nike", "slug": "nike", "count": 7 } ],
    "price": {
      "buckets": [
        { "min": 0, "max": 50000, "count": 1 },
        { "min": 50000, "max": 100000, "count": 4 },
        { "min": 100000, "max": 250000, "count": 3 },
        { "min": 250000, "max": 500000, "count": 2 },
        { "min": 500000, "max": 1000000, "count": 2 },
        { "min": 1000000, "max": 2500000, "count": 0 },
        { "min": 2500000, "max": 5000000, "count": 0 },
        { "min": 5000000, "max": 10000000, "count": 0 },
        { "min": 10000000, "max": null, "count": 0 }
      ]
    },
    "inStock": { "true": 10, "false": 2 }
  }
}
```

- `meta.searchMode`: `"fts"` when full-text search matched, or when nothing matched at all. `"fuzzy"` when full-text search found nothing and `data` holds typo-tolerant title matches; show a hint such as "showing results for similar products".
- `meta.correctedQuery`: with `searchMode: "fuzzy"`, the query in the wording of the products found (`spatu lari` becomes `sepatu lari`). Absent when no word changed. Sizes, numbers and words of up to three letters are never corrected.
- `meta.suggestions`: up to 5 `{title, slug}` closest titles. Present only when `pagination.totalItems` is 0, `q` has 3 to 64 characters, and at least one title is similar enough. Omitted otherwise (never an empty array).
- `facets.categories` / `facets.brands`: top 50 terms by count desc, then name; empty arrays when nothing matches (never `null`).
- `facets.price.buckets`: always all 9 buckets in ascending order with zero counts included. A bucket covers `min <= price < max`, and the last bucket has `max: null`. Edges (IDR): 50 000, 100 000, 250 000, 500 000, 1 000 000, 2 500 000, 5 000 000, 10 000 000.
- `facets.inStock`: counts keyed `"true"` / `"false"`.
- Facet semantics: each dimension honours `q` (in the same `searchMode` as `data`) and every other active filter, but ignores its own filter. For example, with `category=pakaian` the category facet still lists every category's count for the other filters, while the brand, price and inStock facets count only `pakaian` products.
- Requests with `include=facets` are not served from the list cache.

**Headers:**

- `X-Total-Count`: Total number of items (same as `pagination.totalItems`)

**Errors:** `400 BAD_REQUEST` for a `q` longer than 200 characters, or an invalid `page`, `limit`, `minPrice`, `maxPrice`, price range, `inStock` or `include`; `error.details.field` names the parameter.

Returns filtered product list with pagination metadata.

---

## 2.4 Get Product Detail

```http
GET /api/v1/products/{slug}
```

**Path Parameters:**

- `slug` (string): Product slug

**Response:** `200 OK`

```json
{
  "data": {
    "id": "uuid",
    "title": "Samsung Galaxy S24",
    "slug": "samsung-galaxy-s24",
    "description": "Latest Samsung flagship...",
    "price": 12000000,
    "compareAt": 13000000,
    "inStock": true,
    "stock": 42,
    "thumbnail": "https://cdn.toko.com/products/s24.jpg",
    "badges": ["New", "Best Seller"],
    "variants": [
      {
        "id": "uuid",
        "sku": "S24-128-BLACK",
        "price": 12000000,
        "stock": 20,
        "attributes": { "color": "Black", "storage": "128GB" }
      }
    ],
    "images": [
      "https://cdn.toko.com/products/s24-1.jpg",
      "https://cdn.toko.com/products/s24-2.jpg"
    ],
    "imageDetails": [
      {
        "id": "uuid", "url": "https://cdn.toko.com/products/s24-1.jpg", "altText": "Tampak depan", "position": 0,
        "width": 1600, "height": 1200,
        "variants": { "thumb": { "url": "https://cdn.toko.com/products/s24-1-thumb.jpg", "width": 320, "height": 240 } }
      }
    ],
    "specs": [
      { "key": "Display", "value": "6.2 inch Dynamic AMOLED 2X" },
      { "key": "Processor", "value": "Exynos 2400" }
    ],
    "brand": { "id": "uuid", "name": "Samsung", "slug": "samsung" },
    "categoryPath": ["electronics", "smartphones"]
  }
}
```

**Response:** `404 Not Found` — Product not found.

Returns full product detail including variants, images, specs, and metadata.

---

## 2.5 Get Related Products

```http
GET /api/v1/products/{slug}/related
```

**Path Parameters:**

- `slug` (string): Product slug

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "MacBook Air M2",
      "slug": "macbook-air-m2",
      "price": 18000000,
      "thumbnail": "https://cdn.toko.com/products/mba-m2.jpg",
      "rating": 4.8,
      "inStock": true
    }
  ]
}
```

Returns products from the same category as the specified product (excluding the product itself).

---

## 2.6 Personalized Recommendations

```http
GET /api/v1/recommendations/personalized?limit=10
```

**Query Parameters:**

- `limit` (integer): Number of recommendations to return (default: 10, max: 50)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "Samsung Galaxy S24",
      "slug": "samsung-galaxy-s24",
      "price": 12000000,
      "thumbnail": "https://cdn.toko.com/products/s24.jpg",
      "rating": 4.8,
      "inStock": true
    }
  ]
}
```

Public. A signed-in customer whose privacy preferences `analyticsTracking` and `dataProcessing` are on gets products like the ones they looked at ([2.10](#210-product-views)). Everybody else gets the trending products of 2.7.

---

## 2.7 Trending Products

```http
GET /api/v1/recommendations/trending?limit=10
```

**Query Parameters:**

- `limit` (integer): Number of trending products to return (default: 10, max: 50)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "iPhone 15 Pro",
      "slug": "iphone-15-pro",
      "price": 25000000,
      "thumbnail": "https://cdn.toko.com/products/iphone15pro.jpg",
      "rating": 4.9,
      "inStock": true
    }
  ]
}
```

Returns popular products of the store, sorted by rating and recency, or by units sold with `RECOMMENDATIONS_V2_ENABLED`.

---

## 2.8 Frequently Bought Together

```http
GET /api/v1/products/{id}/frequently-bought-together
```

**Path Parameters:**

- `id` (string, UUID or slug): Product identifier (UUID or slug)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "Phone Case",
      "slug": "phone-case",
      "price": 150000,
      "thumbnail": "https://cdn.toko.com/products/case.jpg",
      "rating": 4.5,
      "inStock": true
    }
  ]
}
```

Returns products from the same orders as the specified product. Accepts both UUID and slug as product identifier. An unknown product has an empty list.

---

## 2.9 Customers Also Viewed

```http
GET /api/v1/products/{id}/also-viewed
```

**Path Parameters:**

- `id` (string, UUID or slug): Product identifier (UUID or slug)

**Response:** `200 OK`

```json
{
  "data": [
    {
      "id": "uuid",
      "title": "Galaxy Buds",
      "slug": "galaxy-buds",
      "price": 2000000,
      "thumbnail": "https://cdn.toko.com/products/buds.jpg",
      "rating": 4.7,
      "inStock": true
    }
  ]
}
```

Returns products that visitors of the specified product look at. Accepts both UUID and slug as product identifier. An unknown product has an empty list.

---

## 2.10 Product Views

```http
POST /api/v1/events/product-view
```

**Flag:** `RECOMMENDATIONS_V2_ENABLED`; `404 FEATURE_DISABLED` while it is off.

**Request:** `{"productId": "uuid", "anonId": "visitor id of a guest"}` → `204 No Content`

The storefront sends it once per visit to a product page. The answer does not tell whether the view was stored:

| Sender | Stored when |
|---|---|
| customer (token) | the privacy preferences `analyticsTracking` and `dataProcessing` are on; `anonId` is ignored |
| guest | there is an `anonId` (at most 128 characters); only its keyed hash is stored. The storefront asks for consent |
| expired token | never: nobody knows whose choice counts |

A product that is unknown or not published is ignored. Of one visitor the latest 50 products are kept. A guest view is deleted after 30 days and one of a customer after 180 days, or at once when the customer switches one of the two preferences off.

**Errors:** `400 VALIDATION_ERROR` (`details.field`), `429 RATE_LIMIT_EXCEEDED` (`RATE_LIMIT_PRODUCT_VIEW_MAX`, 60 per `RATE_LIMIT_PRODUCT_VIEW_WINDOW_SEC`, 60, for a customer or for one address of guests).

## 2.11 Why a product is recommended

With `RECOMMENDATIONS_V2_ENABLED` every product of 2.6 to 2.9 has a `reason`, and short lists are filled up:

| `reason` | Source |
|---|---|
| `co_purchase` | orders of the last 180 days that count as sales (paid or later, not cancelled) and hold both products. One order is enough: it costs money and names nobody. Orders with more than 50 lines are left out |
| `browsing` | visitors who looked at both products in the last 30 days; at least 2, so one visitor cannot place a product in a list, and a list does not show what one person looked at |
| `popular` | units sold, then the newest products |

2.8 takes them in this order, 2.9 starts with `browsing`, 2.6 starts from the 10 products the customer looked at last, and 2.7 has only `popular`. Products in stock come first, whatever their reason. The lists of 2.8 and 2.9 hold up to 10 products, never the product itself. The worker job `recommendation_pairs` counts the first two again every `JOB_RECOMMENDATIONS_INTERVAL_SEC` (3600).
