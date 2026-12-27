# Promotions

> **Last Updated:** 2026-08-07

Public storefront discovery endpoints are tenant-scoped by the API tenant resolver:

- `GET /api/v1/vouchers` — active vouchers with rule metadata. Cart checkout remains the eligibility authority.
- `GET /api/v1/flash-sales` — scheduled/active campaigns with server-calculated sale prices, timestamps, and stock.
- Flash-sale quota is reserved atomically when checkout creates an order, committed when payment succeeds, and released when payment expires or the order is cancelled.
- `POST /api/v1/admin/flash-sales` — create a campaign and its product items.
- `GET /api/v1/admin/flash-sales` — list all campaigns with pagination.
- `GET /api/v1/admin/flash-sales/{id}` — get a single campaign with items.
- `PATCH /api/v1/admin/flash-sales/{id}` — update campaign status, dates, and items.

Voucher administration remains available under `/api/v1/admin/vouchers`.

## Quantity Prices

Feature `quantityPricing` (`QUANTITY_PRICING_ENABLED`). A product can have up to 10 tiers: from
`minQty` pieces in one cart line, every piece of the line costs `unitPrice`.

- `GET /api/v1/products/{slug}` shows them as `priceTiers`.
- `GET`/`PUT /api/v1/admin/products/{id}/price-tiers` (`promotions:read`, `promotions:write`) with
  `{"tiers": [{"minQty": 3, "unitPrice": 95000}]}`. `PUT` replaces all tiers. `minQty` is 2 to 10000,
  and every tier must be cheaper than the one before; the first one than the product.
- A tier applies to every variant. A variant that is cheaper anyway keeps its price.
- A flash-sale line has the sale price, whatever its quantity.

## Bundles

Feature `bundles` (`BUNDLES_ENABLED`). A bundle is 2 to 10 variants of the store for one price.

- `GET /api/v1/products/{slug}` shows the bundles with the product that can be bought now: active,
  within `startsAt` and `endsAt`, every item published and in stock.
- `POST /api/v1/carts/{id}/bundles` with `{"bundleId", "qty"}` adds all items or none and answers with
  the cart.
- The cart has no special lines. It counts how many complete sets its ordinary lines have, up to
  the number that was added, and takes what they save from the total. A piece counts for one
  bundle only; the bundle added first comes first. Flash-sale lines do not count.
- What a bundle saved on a line no longer counts for a voucher, neither for its minimum nor for
  its percentage.
- An order keeps the name, the number of sets and the discount (`order_bundles`).
  `pricing.discount` of the order is that of the bundles and the voucher together.

| Endpoint | Permission |
|---|---|
| `GET /api/v1/admin/bundles`, `GET /api/v1/admin/bundles/{id}` | `promotions:read` |
| `POST /api/v1/admin/bundles`, `PATCH`/`DELETE /api/v1/admin/bundles/{id}` | `promotions:write` |

`PATCH` leaves absent fields as they are, replaces `items` as a whole, and removes a time with
`null`.

| Status | Code | When |
|---|---|---|
| 400 | `VALIDATION_ERROR` | `details.field` says which; also when the price is not below the sum of the items |
| 404 | `NOT_FOUND` | no such bundle or product in this store |
| 404 | `FEATURE_DISABLED` | the feature is off |
| 409 | `BUNDLE_UNAVAILABLE` | (cart) the bundle is over, or one of its products is not for sale |
| 409 | `OUT_OF_STOCK` | (cart) `details: {productId, variantId, slug}` |
