# Roadmap

What is still open. [PRD.md](PRD.md) says what the product does today.

## Built, not switched on

Live order status, support chat, recommendations from orders and views, experiments, cart reminders, the loyalty
program and referrals, bundles, quantity prices, newsletter confirmation, two-factor sign-in for staff and image
uploads are built and off by default. The [README](../README.md#features-that-are-off-by-default) lists the
switches, [OPERATOR_TODO.md](OPERATOR_TODO.md) the steps to use them.

## Open

| Topic | What is missing |
|---|---|
| Loyalty per store | Points belong to a person and are shared by all stores. [ADR-012](adr/012-loyalty-per-tenant.md) has the plan; it waits for a decision about the existing balances (OP-08). |
| Staging | A push to `main` goes to production after the tests. No workflow deploys to an environment in between. |

## Under consideration

Nothing here is planned.

| Idea | When it would make sense |
|---|---|
| Search engine (Meilisearch, Elasticsearch) | When search in PostgreSQL gets too slow. Its limits are in the [runbook](ops/RUNBOOK.md#search-scaling-limits-get-apiv1productsq). |
| Trained model for recommendations | When counting orders and views is not good enough |
| Several sellers in one store | Needs seller accounts and commissions |
| Several currencies | One installation has one currency today (`CURRENCY_CODE`), and mail, PDF files and payment expect rupiah |
| gRPC between services | Only if the monolith is split |

## Decided differently

| Earlier plan | Now |
|---|---|
| Generate `openapi.yaml` from the code | It is written by hand. Tests compare it with the router and with real answers. |
| WebSocket for order status | Server-sent events ([ADR-015](adr/015-live-updates-by-polling.md)) |
| A job that starts and ends flash sales | Every query compares the times of a sale, so no job is needed |

## Technical debt

| Area | Issue | Priority |
|---|---|---|
| Store filter | `tenant_guard` reads SQL with simple patterns. It does not check inserts, SQL in Go code, or system jobs. The access matrix covers the routes, not the jobs. | Medium |
| Database | No code uses the tables `plans`, `subscriptions` and `quota_counters`. Nothing writes to `user_recommendation_cache`. | Low |
| Dependencies | `tools/tools.go` keeps sqlc, oapi-codegen and the migrate command in `go.mod` with everything they need. `make sqlc` names its version itself, and nothing in this repository uses the other two. | Low |

An item that is done is removed here in the same change.
