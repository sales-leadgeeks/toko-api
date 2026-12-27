# Query tuning

How to find a slow query, and what was measured last.

1. Find the route: alert `HighLatencyP95...`, or the panel "Top Slow Routes" of the dashboard "API
   Latency & Errors".
2. Find the query. `pg_stat_statements` must be in `shared_preload_libraries` and created with
   `CREATE EXTENSION pg_stat_statements;`:
   ```sql
   SELECT calls, round(mean_exec_time::numeric, 1) AS mean_ms, left(query, 100) AS query
   FROM pg_stat_statements ORDER BY mean_exec_time DESC LIMIT 20;
   ```
3. Look at its plan with `EXPLAIN (ANALYZE, BUFFERS)` in a copy with as much data as production, not in
   production: `ANALYZE` runs the statement.
4. Change the query in `internal/db/queries` (then `make sqlc`) or add an index in a migration, built
   `CONCURRENTLY` in a file of its own.
5. Measure again, first alone and then under load with `perf/k6`, and add the result below.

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

The API needs limits above the load, for example `RATE_LIMIT_GLOBAL_MAX=1000000`,
`RATE_LIMIT_IP_MAX=1000000` and `RATE_LIMIT_USER_MAX=1000000`.

One request at a time, before and after:

| Route | Before | After | Change |
|---|---|---|---|
| `GET /admin/orders`, page 20 | 9.5 s | 19 ms | index `shipments (order_id)`; every row read all shipments of the store |
| `GET /admin/orders?status=PAID` | 1.3 s | 6 ms | the same, and `orders (tenant_id, status, created_at)` |
| `GET /admin/payments/refund-needed` | 1.7 s | 200 ms | two small sets by index instead of every payment |
| `GET /admin/customers` | 1.0 s | 78 ms | `page` and `limit`, semi-join on `orders (tenant_id, user_id, created_at)` |
| `GET /admin/inventory` | 0.87 s | 31 ms | `page` and `limit`; the whole list was 12 MB and still is without them |
| `GET /admin/analytics/overview` | 0.8 s | 100 ms | stock counts in one pass, names only for the best sellers, best sellers cached for `CATALOG_CACHE_TTL_SEC` |
| `GET /recommendations/trending` | 127 ms | 16 ms | the rating of every product is kept in `product_ratings` by a trigger, instead of adding up all reviews; the rating filter and the rating sort of the product list read it too |
| `GET /orders` | 61 ms | 6 ms | `orders (tenant_id, user_id, created_at)` |

Under load, API, database and k6 together on one machine with 4 cores:

- 100 visitors, 25 customers and 3 staff (120 requests per second): every route for shoppers
  stays below 100 ms (p95), and no request fails. The slowest is the trending list. Of the
  staff routes, the customer list, the refund list and the overview take 300 to 560 ms (p95)
  at this load.
- 30 shoppers who buy the same 3 products (`perf/k6/mixed_checkout.js`): 62 ms (p95) for the
  checkout. With 450 pieces in stock, 450 were sold, and no order number was given twice.

Known and accepted: `orders.cart_id`, `inventory_reservations.variant_id` and a few smaller
foreign keys have no index. Queries by variant also name the store and a period, which has an index. The missing ones matter only when a cart, a variant or an account is deleted,
which reads the table once (60 to 100 ms with this data).

