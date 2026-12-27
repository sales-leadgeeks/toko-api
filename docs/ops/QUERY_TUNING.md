# Query Tuning

Target the following expensive flows when investigating latency regressions:

1. Product listing (filters & sorts).
2. Product search (full-text lookups).
3. Related products (category recommendations).
4. Live tenant-scoped analytics/report aggregates (`internal/db/queries/analytics.sql`, `admin_reports.sql`).
5. Orders listing (admin dashboard).

For each query:
- Capture the current plan: `EXPLAIN (ANALYZE, BUFFERS)` in staging with production-like data.
- Record the baseline plan, duration, and buffers in this document or the incident ticket.
- Apply index, statistics, or rewrite changes. Regenerate SQLC artifacts if query definitions change.
- Re-run `EXPLAIN (ANALYZE, BUFFERS)` and document improvements.
- Validate with load tests (`perf/k6`) before promoting to production.

Document owner: Backend Oncall. Update whenever indexes/migrations related to these queries are modified.

## Measured in December 2026

`perf/seed_large.sql` fills a database with 20 000 products, 300 000 orders and 100 000
reviews. `perf/k6/store_mix.js` sends the requests of visitors, customers and staff and
checks every route against the target of 250 ms (p95). To repeat it:

```bash
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f perf/seed_large.sql
```

```bash
k6 run -e BASE_URL=http://localhost:8080 -e CUSTOMER_TOKEN=... -e STAFF_TOKEN=... perf/k6/store_mix.js
```

Then read `pg_stat_statements` by `mean_exec_time` and look at the plan of what is on top.

One request at a time, before and after:

| Route | Before | After | Change |
|---|---|---|---|
| `GET /admin/orders`, page 20 | 9.5 s | 19 ms | index `shipments (order_id)`; every row read all shipments of the store |
| `GET /admin/orders?status=PAID` | 1.3 s | 6 ms | the same, and `orders (tenant_id, status, created_at)` |
| `GET /admin/payments/refund-needed` | 1.7 s | 200 ms | two small sets by index instead of every payment |
| `GET /admin/customers` | 1.0 s | 78 ms | `page` and `limit`, semi-join on `orders (tenant_id, user_id, created_at)` |
| `GET /admin/inventory` | 0.87 s | 31 ms | `page` and `limit`; the whole list was 12 MB and still is without them |
| `GET /admin/analytics/overview` | 0.8 s | see below | stock counts in one pass, names only for the best sellers, best sellers cached for `CATALOG_CACHE_TTL_SEC` |
| `GET /orders` | 61 ms | 6 ms | `orders (tenant_id, user_id, created_at)` |

Known and accepted: `orders.cart_id`, `inventory_reservations.variant_id` and a few smaller
foreign keys have no index. They matter only when a cart, a variant or an account is deleted,
which reads the table once (60 to 100 ms with this data).

