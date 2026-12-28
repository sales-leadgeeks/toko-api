# Promotions

> **Last Updated:** 2026-12-27

## Vouchers

`GET /api/v1/vouchers` (public) lists the vouchers of the store that can be used now, by `priority`, with their rules
(`PublicVoucher` in the spec). Whether one applies to a cart is decided by
[the cart](cart.md#36-apply-voucher) and again by [the checkout](checkout.md#voucher). Staff manage vouchers with
`/api/v1/admin/vouchers` ([admin.md 6.5](admin.md#65-create-voucher)).

## Flash Sales

`GET /api/v1/flash-sales` (public) lists the published campaigns that have not ended and start within 90 days, with their
products, sale prices and remaining stock. `phase` is `upcoming` or `live`. Correct a countdown with
`meta.serverTime`.

- To buy at the sale price, add the product to the cart with `campaignId` ([cart.md 3.3](cart.md#33-add-item-to-cart)). When the
  sale ends, the line goes back to the normal price, and the checkout asks the shopper to confirm it.
- A checkout reserves the stock of the sale. The payment commits it; it is free again when the order expires or is
  cancelled.
- Staff manage campaigns with `/api/v1/admin/flash-sales` ([admin.md 6.1](admin.md#61-list-flash-sale-campaigns)).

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
- `POST /api/v1/carts/{id}/bundles` with `{"bundleId", "qty"}` (`qty` is 1 without it) adds all items or none and answers with
  the cart.
- The cart has no special lines. It counts how many complete sets its ordinary lines have, up to
  the number that was added, and takes what they save from the total. A piece counts for one
  bundle only; the bundle added first comes first. Flash-sale lines do not count.
- What a bundle saved on a line no longer counts for a voucher, neither for its minimum nor for
  its percentage.
- `pricing.discount` of an order is that of the bundles and the voucher together.

| Endpoint | Permission |
|---|---|
| `GET /api/v1/admin/bundles`, `GET /api/v1/admin/bundles/{id}` | `promotions:read` |
| `POST /api/v1/admin/bundles`, `PATCH`/`DELETE /api/v1/admin/bundles/{id}` | `promotions:write` |

`PATCH` leaves absent fields as they are, replaces `items` as a whole, and removes a time with
`null`.

| Status | Code | When |
|---|---|---|
| 400 | `VALIDATION_ERROR` | (staff) `details.field` says which; also when the price is not below the sum of the items |
| 400 | `BAD_REQUEST` | an invalid id, or (cart) a `qty` below 1 |
| 404 | `NOT_FOUND` | no such bundle or product in this store |
| 404 | `FEATURE_DISABLED` | the feature is off |
| 409 | `BUNDLE_UNAVAILABLE` | (cart) the bundle is over, or one of its products is not for sale |
| 409 | `OUT_OF_STOCK` | (cart) `details: {productId, variantId, slug}` |
