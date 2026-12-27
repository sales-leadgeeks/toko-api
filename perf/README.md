# Load tests

[k6](https://k6.io) scripts, and `seed_large.sql`, which fills an empty, migrated database with the volume of a
store after two years. The last results are in [QUERY_TUNING.md](../docs/ops/QUERY_TUNING.md). Never run them
against a store that is used for anything else, or with keys of a real provider.

| Script | What it does | Needs |
|---|---|---|
| `k6/read_heavy.js` | product list and one product; also the check `perf-smoke` of pull requests | `go run ./cmd/tools/seeder`, or `TEST_SLUG` |
| `k6/store_mix.js` | visitors, customers and staff on all important routes; the target counts for each route | `seed_large.sql`; `CUSTOMER_TOKEN`, `STAFF_TOKEN` |
| `k6/mixed_checkout.js` | shoppers with an account each buy the same few products | `seed_large.sql` or the seeder |
| `k6/webhook_burst.js` | courier callbacks in a burst. The order id in the script does not exist, so every request gets `400`: put the id of an order into it first | |

## Run

Start the API with test providers and with request limits above the load:

```bash
PAYMENT_PROVIDER=stub SHIPPING_PROVIDER=rajaongkir-mock \
RATE_LIMIT_GLOBAL_MAX=1000000 RATE_LIMIT_IP_MAX=1000000 RATE_LIMIT_USER_MAX=1000000 \
RATE_LIMIT_LOGIN_MAX=1000000 go run ./cmd/api
```

```bash
k6 run -e BASE_URL=http://localhost:8080 -e VUS=20 -e DURATION=45s perf/k6/read_heavy.js
k6 run -e BASE_URL=http://localhost:8080 -e CUSTOMER_TOKEN=... -e STAFF_TOKEN=... perf/k6/store_mix.js
k6 run -e BASE_URL=http://localhost:8080 -e VUS=30 -e HOT=3 perf/k6/mixed_checkout.js
```

The variables `VUS`, `DURATION` and `HTTP_P95` have defaults in each script. `store_mix.js` reads `VISITORS`,
`CUSTOMERS` and `STAFF` instead of `VUS`.

Keep summaries for comparison in `perf/results/` (`--summary-export <file>`). `chaos/` describes what happens when
a dependency fails.
