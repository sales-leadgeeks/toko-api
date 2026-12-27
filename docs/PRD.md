# Product requirements

## Problem

Small shops in Indonesia need the whole path of an online sale: products, cart, payment, shipping and
support. Connecting a payment gateway, a courier and a web shop one by one is expensive. Toko API offers
it as one API that a web shop can build on.

## Users

| Who | Needs |
|---|---|
| Customer | Find products, order, pay, follow the parcel, return goods, get help |
| Staff of a store | Manage products, stock, prices, orders, returns, customers and support, each with the rights of their role |
| Owner of a store | Settings, staff, reports |
| Frontend developer | A documented API whose answers match the documents |
| Operator | Deploy, watch and repair the service |

## What it does

Items marked *off* are built and off by default. The
[README](../README.md#features-that-are-off-by-default) lists the switches.

**Catalog.** Products with variants, images, brands, categories, weight and status. Search in PostgreSQL
with facets, tolerance for typing errors, suggestions and trending searches. Saved searches with alerts.
Related products and recommendations; better ones from orders and views (*off*). Upload of images (*off*).

**Cart and checkout.** Carts of guests and customers, merged after the sign-in. Current prices, with a
notice when one changed. Shipping prices from the courier, set by the server. One order per checkout, also
when the request is repeated. Order and stock are saved in one step. When the payment link cannot be made,
the order stays and the customer tries again.

**Payment.** Midtrans and Xendit, or bank transfer with a proof that staff confirm. Late payments and wrong
amounts are held for staff. Refunds, also of a part.

**Shipping.** Tracking by callbacks of the courier and by asking RajaOngkir. Invoices as PDF.

**Promotions.** Vouchers with a percentage or an amount, limits and conditions; one voucher per cart. Flash
sales with a limited quantity that start and end by themselves. Bundles and quantity prices (*off*).

**Loyalty.** Points, tiers and rewards. Points for orders by the rules of the store, and referrals (*off*).

**After the order.** Returns with refund progress, support tickets with live chat (*off*), live order status
(*off*), reviews with votes and photos, questions and answers.

**Messages.** Mail in Indonesian and English, in-app notifications, web push, alerts for stock and price,
newsletter, reminders of carts (*off*). Signed webhooks for systems of the merchant.

**Stores.** One installation serves several stores. Each has its own products, orders, customers, staff
and look. A person has one account for all stores. Loyalty points are still shared between stores
([ADR-012](adr/012-loyalty-per-tenant.md)).

**Administration.** Seven staff roles. Changes of many products or orders at once, import and export as CSV, reports
as CSV and PDF, audit log. Two-factor sign-in for staff (*off*). Feature flags and experiments (*off*).

**Privacy.** Customers see, export and delete their data. Statistics and marketing mail need their consent.

## Targets

| What | Target |
|---|---|
| Answer time of public endpoints (p95) | below 250 ms |
| Errors of public endpoints | below 1 % |
| Delivery of a webhook (p99) | below 1500 ms |
| Release | Migrations finish before the new version starts. A version that is not healthy is replaced by the previous one. |

[SLO.md](ops/SLO.md) says how they are measured, [QUERY_TUNING.md](ops/QUERY_TUNING.md) has the last results.

## Not included

- The web shop and the admin pages. They are in another repository.
- Several sellers within one store.
- Several currencies.
- A separate search engine.
