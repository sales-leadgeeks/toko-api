# Architecture

Toko API is a modular monolith in Go. One repository builds the programs below; they share the
packages in `internal/`, one PostgreSQL database and one Redis. The decisions behind this are in
[adr](adr/README.md).

```
 Storefront, admin ──REST, events──▶ ┌────────┐ ──▶ Midtrans, Xendit, RajaOngkir
 Payment and courier callbacks ────▶ │  api   │ ──▶ object storage (images), SMTP (account mail)
                                     └───┬────┘
                               ┌─────────┴─────────┐
                          PostgreSQL 16         Redis 7   cache, locks, limits, queues
                               └─────────┬─────────┘
                                     ┌───┴────┐ ──▶ SMTP, web push, webhooks of merchants
                                     │ worker │ ──▶ RajaOngkir (tracking)
                                     └────────┘
```

## Programs

| Program | Source | Purpose |
|---|---|---|
| `api` | `cmd/api` | All HTTP endpoints, and the two runners that send product alerts |
| `worker` | `cmd/worker` | Queues `webhook-delivery`, `email-delivery` and `push-delivery`, the outbox relay, the periodic jobs and the popularity refresh |
| `migrate` | `cmd/migrate` | Applies the migrations it contains |
| tools | `cmd/tools/*` | `seeder` (demo data), `vapid_keygen` (web push keys), `tenant_guard` (checks SQL for store filters), `backfill_tenant` (sets a store on old rows) |

`internal/app` puts the programs together: `process.go` and `delivery.go` for both, and for the API
`handlers.go` (services and handlers), `router.go` (middlewares), `routes.go` and `routes_admin.go`
(every route), `limits.go` (rate limits) and `alerts.go`.

## Packages

A domain package usually has a handler (HTTP), a service (rules) and uses the queries generated in
`internal/db/gen`. `internal/config` reads the settings, `internal/features` holds the switches of
optional features ([what is off by default](../README.md#features-that-are-off-by-default)).

| Area | Packages in `internal/` |
|---|---|
| Store and catalog | `catalog` (products, search, facets, cache, popularity), `storefront` (branding and features of a store), `media` (uploaded images), `reviews`, `qa` (questions), `search` (suggestions, trending, saved searches), `recommendations`, `experiments` (flags and variants) |
| Buying | `cart`, `pricing` (tax, bundles, quantity prices), `voucher`, `campaign` (flash sales), `bundles` (their administration), `checkout`, `reservation` (gives back stock, quota and voucher uses), `payment`, `shipping`, `order`, `invoice` (PDF) |
| Customer | `auth` (sign-in, sessions, two-factor), `user` (addresses), `privacy` (consent, export, deletion), `favorites`, `alerts` (back in stock, price drop), `loyalty` (points, tiers, referrals), `support` (tickets), `newsletter`, `marketing` (cart reminders) |
| Administration | `admin` (catalog, orders, reports, exports, imports), `analytics`, `platform` (returns, refunds, inventory, customers, settings, onboarding), `rbac` (staff roles and permissions), `stockalert` (low stock), `audit` |
| Events and messages | `events` (outbox and relay), `notify` (webhooks, mail of events), `notifications` (in-app), `push` (web push), `mail` (wording and account mail), `queue`, `stream` (server-sent events), `jobs` (periodic jobs) |
| Base | `app`, `config`, `features`, `common` (answers, errors, idempotency, SMTP), `tenant` (store of a request), `security` (CORS, CSRF, headers, body limits, client address), `ratelimit`, `httpserver`, `health`, `obs` (metrics, traces, logs), `resilience` (circuit breaker, retries), `redisclient`, `lock`, `money`, `db/queries` (SQL), `db/gen` (generated, do not edit), `db/txretry` |
| Tests only | `testutil/*` |

## A request

```mermaid
sequenceDiagram
    participant C as Client
    participant E as Middlewares
    participant H as Handler
    participant S as Service
    participant D as PostgreSQL
    participant R as Redis
    C->>E: request
    E->>R: rate limits
    E->>D: membership and role, on routes that need them
    E->>H: user, store and role in the context
    H->>S: call
    S->>R: cache, only for some reads
    S->>D: queries, writes in one transaction
    S-->>H: result
    H-->>C: JSON
```

Every request passes, in this order: request id, recovery from panics, client address behind proxies,
tracing, metrics, access log, recovery again (so that metrics and log see the `500`), security headers,
CORS, body limit, limit of requests at once (uploads have their own), CSRF. Below `/api/v1` follow the rate
limits (address, user, all guests) and the store. Sign-in, membership, permission, feature switch and `Idempotency-Key` are set per
route. The access matrix in `internal/app/access_routes_test.go` lists who may call each route, and
`TestAccessMatrix` proves it.

`openapi.yaml` is compared with the router, and with the answers of the running API
(`internal/app/contract_*_test.go`).

## PostgreSQL

The schema is the sum of the files in `migrations/`. Queries are written in `internal/db/queries/` and
turned into Go by sqlc; a few that are built at run time use pgx directly.

| Area | Tables |
|---|---|
| Stores | `tenants`, `tenant_settings`, `tenant_memberships` |
| Accounts | `users`, `sessions`, `session_used_tokens`, `password_resets`, `email_verifications`, `user_two_factor`, `user_recovery_codes`, `addresses`, `user_privacy_preferences`, `privacy_preference_changes` |
| Catalog | `products`, `product_variants`, `product_images`, `product_specs`, `categories`, `brands`, `product_sales`, `product_ratings`, `product_price_tiers`, `bundles`, `bundle_items`, `media_deletions` |
| Buying | `carts`, `cart_items`, `cart_bundles`, `vouchers`, `voucher_usages`, `flash_sale_campaigns`, `flash_sale_items`, `flash_sale_order_items`, `inventory_reservations` |
| Orders | `orders`, `order_items`, `order_bundles`, `order_number_counters`, `order_invoices`, `invoice_counters`, `payments`, `payment_events`, `payment_proofs`, `shipments`, `shipment_events`, `returns`, `refunds` |
| Customers | `favorites`, `reviews`, `review_votes`, `review_photos`, `product_questions`, `question_votes`, `support_tickets`, `support_messages`, `saved_searches`, `search_history`, `product_alert_subscriptions`, `newsletter_subscribers`, `marketing_messages`, `loyalty_*`, `referral_codes`, `referrals` |
| Signals | `search_query_visitors`, `user_product_views`, `guest_product_views`, `order_product_pairs`, `product_view_pairs`, `feature_flags`, `experiments`, `experiment_exposures` |
| Messages and operation | `domain_events` (the outbox), `webhook_endpoints`, `webhook_deliveries`, `webhook_dlq`, `queue_dlq`, `notifications`, `push_subscriptions`, `push_preferences`, `product_alert_events`, `product_alert_deliveries`, `low_stock_alerts`, `audit_logs` |

**Lock order.** Every transaction that changes the money or stock of an order takes its locks in this
order, so that two of them cannot block each other: `carts` and their items, `orders`, `payments`,
`inventory_reservations` (ascending variant), `product_variants` (ascending id), `flash_sale_order_items` and
`flash_sale_items` (ascending id), `vouchers` (ascending id) and their uses. The rule and its exceptions are
in `internal/reservation/reservation.go`. A transaction that PostgreSQL still aborts runs again
(`internal/db/txretry`).

## Redis

Queued tasks are the only data that Redis alone holds, so let it save to disk
([disaster recovery](ops/DISASTER_RECOVERY.md#redis)). The API keeps serving without Redis: the
[runbook](ops/RUNBOOK.md#redis-outage) lists the effect on each feature.

| Use | Key |
|---|---|
| Catalog cache | `{cache}:tenant:{store}:catalog:products:list:popular`, `{cache}:tenant:{store}:catalog:products:detail:{slug}` |
| Best sellers of the admin overview | `{cache}:tenant:{store}:admin:top-products:{range}` |
| Analytics cache | `{cache}:analytics:sales:{store}:{timezone}:{from}:{to}`, `{cache}:analytics:top:{store}:{from}:{to}:{limit}:{offset}` |
| Shipping quotes | `shipping:quote:v1:{store}:{origin}:{courier}:{weight}:{city}` |
| `Idempotency-Key` | `idem:{sha256 of store, user, method, path and key}` |
| Payment callback seen | `wh:{provider}:{sha256 of the body}` |
| Courier callback seen | `shwh:{courier}:{sha256 of query and body}` |
| Webhook sent | `wh:{endpoint}:{event}` |
| Locks | `lock:delivery:{delivery}`, `lock:payment-intent:{store}:{order}`, `lock:outbox:relay`, `lock:job:{job}` |
| Queues | `{q}:queue:{kind}`, `{q}:{kind}:processing`, `{q}:dedup:{kind}:{key}` |
| Rate limits | `{rl}{limit}:{who}`, for example `rl:ip:203.0.113.9` |

`{cache}` is `REDIS_CACHE_PREFIX` (`cache`), `{q}` is `QUEUE_REDIS_PREFIX` (`q`) and `{rl}` is
`RATE_LIMIT_REDIS_PREFIX` (`rl:`).

## Events and messages

1. A change of an order, payment, shipment or return stores its event with `events.Bus.Record` in the
   same transaction. `domain_events` is the outbox: `dispatched_at` is empty until everybody was told.
2. After the commit, `DispatchLogged` tells the receivers. It schedules a webhook delivery per endpoint of
   the store, writes the in-app notification, and queues `{eventId, topic}` for mail and push. A failure is
   logged and does not fail the request.
3. The worker sends. It writes mail and push from the stored event at that moment: mail in the language of
   the customer, push in Indonesian. A task that keeps failing goes to `queue_dlq` after `QUEUE_MAX_ATTEMPTS`; a webhook delivery
   goes to `webhook_dlq` after its own number of attempts.
4. The outbox relay looks every `OUTBOX_RELAY_INTERVAL_SEC` for events that were not dispatched and
   repeats step 2. Receivers know the event id, so nobody is told twice.

Exceptions:

- Price and stock changes of a product are stored after the commit. One that cannot be stored is logged.
- Product alerts are written with their own outbox (`product_alert_deliveries`) and sent by the API's
  alert runners. Webhooks never receive them, nor cart reminders.
- Account and newsletter mail holds tokens that must not be stored, so the API sends it itself in the
  background (`mail.Mailer`).

The texts of all mail are in `internal/mail/templates`, in Indonesian and English. A test keeps a copy of
every mail in both languages. Topics and payloads are in [contracts/webhooks.md](contracts/webhooks.md) and
[contracts/notifications.md](contracts/notifications.md).

## Live updates

`GET /orders/{id}/events` and the events of support tickets are server-sent events (`internal/stream`). One
watcher per process reads the state of all watched rows with one query every one or two seconds, so
nothing has to announce a change ([ADR-015](adr/015-live-updates-by-polling.md)). Streams may use a quarter of
`HTTP_MAX_INFLIGHT`, and five per person. Both features are off by default.

## Jobs of the worker

The periodic jobs run only with `WORKER_JOBS_ENABLED=true`. It is `false` by default; production needs it on.

| Job | Every | Does |
|---|---|---|
| `checkout_expiry` | 60 s | Ends unpaid orders after the payment deadline and 10 more minutes, and gives back stock, quota and voucher use |
| `shipment_tracking` | 5 min | Asks RajaOngkir about parcels on their way |
| `search_alerts` | 15 min | Tells customers about new products that match a saved search; deletes old search activity |
| `low_stock` | 5 min | Tells staff about low stock, in stores that want it |
| `cart_reminders` | 10 min | Reminds customers of carts; needs `CART_REMINDERS_ENABLED` |
| `loyalty` | 5 min | Gives and takes back points; needs `LOYALTY_PROGRAM_ENABLED` |
| `recommendation_pairs` | 1 h | Counts products bought and viewed together; needs `RECOMMENDATIONS_V2_ENABLED` |
| `refunds` | 1 h | Asks the gateways about refunds they accepted but had not paid out; opens the return again when one failed |
| `housekeeping` | 1 h | Deletes expired sign-in data, old views, lines of old guest carts, old failed tasks and files of deleted images |

`internal/jobs.Runner` takes the Redis lock `lock:job:{job}` for each run, so one worker at a time runs a job.
Every job can be repeated without harm. Two more always run in the worker: the outbox relay (15 s) and
`product_sales_refresh` (5 min, `PRODUCT_SALES_REFRESH_SEC`), which counts sold units for the sort by popularity.
Intervals, counters and problems: [runbook](ops/RUNBOOK.md#periodic-jobs-worker).

## Other systems

| System | Used for | Code |
|---|---|---|
| Midtrans, Xendit | Payment, callbacks, refunds | `internal/payment` |
| RajaOngkir | Shipping prices and tracking | `internal/shipping` |
| S3-compatible storage | Product images and review photos, off by default | `internal/media` |
| SMTP | Mail | `internal/common` (sender), `internal/mail`, `internal/notify` |
| Web push services | Pushes to browsers | `internal/push` |
| Endpoints of merchants | Signed webhooks | `internal/notify` |
| Prometheus, OpenTelemetry collector | Metrics and traces | `internal/obs` |

## Rules that hold everywhere

| Topic | How |
|---|---|
| Stores | `X-Tenant-ID` names the store (`internal/tenant`, [DESIGN](DESIGN.md#stores)). Queries for data of a store filter by it. Roles and permissions belong to the membership in a store (`internal/rbac`). |
| Sign-in | Access token (HS256, 15 minutes) and a refresh token in a cookie, with sessions in PostgreSQL |
| Answers | `common.JSON` and `common.WriteError`; an unexpected error is logged and answered with a general `500` |
| Repeated requests | Checkout keeps its `Idempotency-Key` on the order. Other writes use the Redis middleware. Payment intents and refunds are never sent twice by the client (`internal/payment/httpclient.go`). |
| Timeouts | Server: `HTTP_*_TIMEOUT_SEC`; streams extend it with `httpserver.KeepOpen`. Payment and shipping calls: 15 s. Redis: 2 s to connect, 1 s per command. |
| Circuit breakers | `payment-midtrans`, `payment-xendit`, `shipping-rates`, `shipping-track`, `webhook-delivery`, `media-storage`, `redis` |
| Audit | Requests to sign-in, admin and analytics, and the export and deletion of an account, go to `audit_logs`. Sampling (`AUDIT_SAMPLING_RATE`) drops only reads. |
| Metrics | The API and the worker each serve `/metrics` |
| Shutdown | API: not ready, wait, close the port, finish requests, close connections. Worker: take no task, finish what runs, return the rest ([runbook](ops/RUNBOOK.md#shutdown)). |

## Deployment

A push to `main` runs `.github/workflows/deploy.yml`: tests, build, upload over SSH, and `deploy/release.sh` on the
host. The script applies the migrations, replaces the binaries, restarts the systemd services `toko-api`
and `toko-worker` and checks their health. When a check fails it puts the previous binaries back.
Migrations stay, because they only add to the schema ([runbook](ops/RUNBOOK.md#release-and-rollback)).

`deploy/k8s` has manifests for Kubernetes. No workflow uses them; the [README](../README.md#deployment) has
the commands. Use one of the two ways per environment.
