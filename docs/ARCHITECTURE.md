# Architecture — Toko API

## High-Level Overview

Toko API is a Go modular monolith backed by PostgreSQL and Redis. The repository builds separate `api`, `worker`, and `migrate` binaries; the API and worker share the domain packages and database. Each business domain lives in its own `internal/<domain>` package with handler, service, and data-access layers.

```
┌──────────────┐      ┌──────────────────────────────────────────────────┐
│  Storefront  │─────▶│                  toko-api (cmd/api)              │
│  (frontend)  │ REST │  ┌────────┬────────┬────────┬────────┬────────┐  │
└──────────────┘      │  │  auth  │catalog │  cart  │checkout│ order  │  │
                      │  ├────────┼────────┼────────┼────────┼────────┤  │
┌──────────────┐      │  │payment │shipping│voucher │campaign│  qa    │  │
│   Couriers   │─────▶│  ├────────┼────────┼────────┼────────┼────────┤  │
│(webhooks in) │      │  │reviews │loyalty │ push   │notify  │ audit  │  │
└──────────────┘      │  ├────────┼────────┼────────┼────────┼────────┤  │
                      │  │ admin  │analytics│events │platform│ health │  │
┌──────────────┐      │  └────────┴────────┴────────┴────────┴────────┘  │
│Payment Gw    │◀────▶│                                                  │
│(Midtrans/    │      └──────────┬──────────────────────┬────────────────┘
│ Xendit)      │                 │                      │
└──────────────┘           ┌─────▼─────┐          ┌─────▼─────┐
                           │PostgreSQL │          │   Redis   │
                           │  16       │          │   7       │
                           └───────────┘          └───────────┘
```

## Entrypoints

| Binary | Source | Purpose |
|--------|--------|---------|
| `api` | `cmd/api` | HTTP API server — all REST endpoints |
| `worker` | `cmd/worker` | Background consumers for the `webhook-delivery`, `email-delivery` and `push-delivery` queues, the outbox relay that re-dispatches undispatched domain events, and periodic jobs (checkout expiry, shipment tracking, saved-search alerts) |
| `migrate` | `cmd/migrate` | Schema migration runner (embeds SQL files) |
| tools | `cmd/tools/*` | Maintenance CLIs (`tenant_guard`, `backfill_tenant`, `vapid_keygen`) |

## Package Architecture

```
internal/
├── admin/          # Admin CRUD handlers (catalog, orders, analytics, reports + CSV)
├── analytics/      # Tenant-scoped sales analytics (live queries + Redis cache)
├── app/            # Application wiring helpers
├── audit/          # Audit logging with sampling and HTTP recorder
├── auth/           # JWT authentication, sessions, password reset, email verification
├── cache/          # Generic cache abstractions
├── campaign/       # Flash-sale campaign management
├── cart/           # Cart lifecycle (create, items, voucher, merge, quotes)
├── catalog/        # Product catalog with Redis caching
├── checkout/       # Checkout transaction (order + inventory reservation), then payment intent
├── common/         # Shared utilities (auth context, JSON responses, email, idempotency)
├── config/         # Environment-driven configuration via koanf
├── db/
│   ├── gen/        # sqlc-generated Go code (DO NOT EDIT)
│   └── queries/    # SQL source files for sqlc
├── events/         # Domain event bus (domain_events outbox), fan-out, outbox relay
├── favorites/      # Wishlist / favorites
├── health/         # Liveness and readiness probes
├── http/           # HTTP-layer helpers
├── experiments/    # Feature flags and experiments: assignment by hash, exposures, admin
├── httpserver/     # Server timeouts, ordered shutdown, deadlines of streams
├── jobs/           # Worker periodic jobs: runner, checkout expiry, shipment tracking
├── lock/           # Distributed locking (Redis)
├── loyalty/        # Points-based loyalty program
├── notifications/  # In-app notification centre
├── notify/         # Outbound webhook delivery (HMAC, retry, DLQ) and queued transactional email
├── obs/            # Observability: Prometheus, OpenTelemetry, structured logging
├── order/          # Order queries and admin status transitions
├── payment/        # Payment intent, webhook handlers (Midtrans, Xendit)
├── platform/       # Cross-cutting platform handlers (privacy, returns, tenants)
├── pricing/        # Tax and pricing calculations
├── push/           # Web push (VAPID) subscriptions and delivery
├── qa/             # Product Q&A
├── queue/          # Redis-based task queue with DLQ and visibility timeouts
├── ratelimit/      # Sliding-window rate limiter (global, IP, user, login)
├── recommendations/# Collaborative-filtering recommendation engine
├── reservation/    # Lock-ordered inventory reservation release helpers
├── repo/           # Repository pattern helpers
├── redisclient/    # Redis client: short waits, breaker, error metrics
├── resilience/     # Circuit breakers, jittered retry, HTTP client and transport
├── reviews/        # Product reviews with aggregated stats
├── search/         # Saved searches with alerts, suggestions, trending
├── security/       # CORS, CSRF, HSTS, body-size limits
├── services/       # Cross-domain service adapters (tenant-scoped repos)
├── shipping/       # Shipping cost estimation (RajaOngkir), tracking webhooks and waybill tracker
├── tenant/         # Multi-tenant resolver (header / subdomain)
├── user/           # User profile and address management
└── voucher/        # Voucher engine (percentage, fixed, free-shipping, per-user limits)
```

## Data Layer

### PostgreSQL (primary store)

- 38 migrations from `000001_create_users_table` through `000038_recommendations_tracking`.
- SQL queries authored in `internal/db/queries/` and code-generated by **sqlc**.
- Key tables: `users`, `products`, `product_variants`, `orders`, `order_items`, `payments`, `carts`, `cart_items`, `vouchers`, `tenants`, `tenant_memberships`, `audit_logs`, `domain_events`, `webhook_endpoints`, `webhook_deliveries`, `queue_dlq`.

### Redis

| Use case | Key pattern |
|----------|------------|
| Catalog cache | `{REDIS_CACHE_PREFIX}:tenant:{tenant_id}:catalog:products:list:popular` and `...:detail:{slug}` (default prefix: `cache`) |
| Analytics cache | `{REDIS_CACHE_PREFIX}:analytics:sales:{from}:{to}` and `...:top:{limit}:{offset}` (not tenant-keyed) |
| Idempotency guard | `idem:{sha256(Idempotency-Key)}` |
| Payment webhook replay | `wh:{provider}:{sha256(body)}` |
| Shipping webhook replay | `shwh:{courier}:{sha256(body)}` |
| Outbound webhook replay | `wh:{endpoint_uuid}:{event_uuid}` |
| Distributed delivery locks | `lock:delivery:{delivery_uuid}`, `lock:outbox:relay` (one outbox relay sweep at a time) |
| Periodic job locks | `lock:job:{job_name}` (`checkout_expiry`, `shipment_tracking`) |
| Task queue | `{QUEUE_REDIS_PREFIX}:queue:{kind}`, `{QUEUE_REDIS_PREFIX}:{kind}:processing`, and `{QUEUE_REDIS_PREFIX}:dedup:{kind}:{key}` (default prefix: `q`) |
| Rate limiting | `{RATE_LIMIT_REDIS_PREFIX}{scope}:{key}` (default prefix: `rl:`) |

## Periodic Jobs

`cmd/worker` runs `internal/jobs.Runner` beside the webhook queue worker when
`WORKER_JOBS_ENABLED=true` (default `false` for the release that introduced it; see the RUNBOOK).
Each job runs on its own ticker; every tick takes the Redis lock `lock:job:<name>` once
(`lock.Locker.TryLock`, TTL `JOB_LOCK_TTL_SEC`) so only one replica runs it, and every write is
conditional so an overlapping run is harmless. Each run logs a `job run` line with counters and the
runner logs `jobs heartbeat` every `WORKER_HEARTBEAT_SEC`. Every periodic job, the outbox relay, the
popularity refresh and the API's product alert runners report `worker_job_*` metrics (`internal/obs/jobs.go`);
the worker serves them on `WORKER_METRICS_ADDR` (default `127.0.0.1:8081`).

- `checkout_expiry` (`JOB_CHECKOUT_EXPIRY_*`): per active tenant, expires `PENDING_PAYMENT` orders
  past payment deadline + grace to `EXPIRED` (one order per transaction, order row locked with
  `SKIP LOCKED`), releases stock and flash-sale quota, emits `payment.expired` + `order.canceled`
  (silently for backlog), then releases expired reservations left on `CANCELLED`/`EXPIRED` orders.
- `shipment_tracking` (`JOB_SHIPMENT_TRACKING_INTERVAL_SEC`, `SHIPMENT_TRACK_*`): polls RajaOngkir
  for `SHIPPED`/`OUT_FOR_DELIVERY` shipments through a circuit breaker with per-shipment backoff
  (`shipments.track_*` columns) and a per-tick call cap, applying forward status changes through
  `shipping.Service`.

**Settlement lock order** (worker, payment webhook, admin payment confirmation, customer cancel,
payment intent creation, checkout): `orders` row → `payments` → `inventory_reservations` (ascending
`variant_id`) → `product_variants` (ascending id) → `flash_sale_order_items` / `flash_sale_items`
(ascending id) → `vouchers`. Checkout reserves all variants in ascending id before any flash-sale
row, and checkout, the webhook, cancel and the per-order expiry transaction retry on deadlock
(`internal/db/txretry`).

## Domain Events and Notification Delivery

Emitters (checkout, order cancellation, expiry, payment webhooks, shipping, returns) call `events.Bus.Record` inside their business transaction. It inserts a `domain_events` row with `dispatched_at = NULL` (the table is the outbox), so a change is never without its event. After the commit `DispatchLogged` fans the event out: webhook deliveries are scheduled, in-app notifications are created (unique per event and user), and opaque `{eventId, topic}` tasks are enqueued for `email-delivery` and `push-delivery` (deduplicated by event id). When every handler succeeds the row is marked dispatched; otherwise the failure is recorded and the worker's outbox relay re-dispatches it. The row also stores the emitting request's `tenant_id`; the relay restores it before re-dispatching, because webhook scheduling only targets the event tenant's endpoints. A failed fan-out is logged with the request logger and never fails the request; `DispatchLogged` runs detached from client cancellation. Price and stock changes of a product are the exception: their events (`EmitProductChanges`) are stored after the commit, and one that cannot be stored is logged.

The wording of all mail is in `internal/mail/templates` (`id.tmpl`, `en.tmpl`), with one HTML and one plain-text layout. `notify.EmailContent` reads what an order mail shows from the store of the event when the mail is sent. Account and newsletter mail does not pass the queue: it carries tokens, which must not be stored, so the API sends it in the background (`mail.Mailer`). A test keeps a golden file of every mail in both languages.

`cmd/worker` loads the event for each email/push task, renders the message and sends it (SMTP, or VAPID web push to the user's stored subscriptions honouring push preferences). Failures retry with backoff and land in `queue_dlq` after `QUEUE_MAX_ATTEMPTS`; errors stored there are redacted so the global admin DLQ exposes no recipient address or endpoint URL.

## Request Flow

```mermaid
sequenceDiagram
    participant Client
    participant Middleware as Middleware Stack
    participant Handler
    participant Service
    participant DB as PostgreSQL
    participant Cache as Redis

    Client->>Middleware: HTTP Request
    Note over Middleware: RequestID → Recover<br/>→ Inflight guard → Tracing<br/>→ Metrics → Logger → Security<br/>→ CORS → BodyLimit → CSRF<br/>→ RateLimit → TenantResolve
    Middleware->>Handler: Route handler (auth and tenant membership where required)
    Handler->>Service: Business logic call
    Service->>Cache: Check cache
    alt Cache hit
        Cache-->>Service: Cached data
    else Cache miss
        Service->>DB: SQL query (sqlc)
        DB-->>Service: Result
        Service->>Cache: Populate cache
    end
    Service-->>Handler: Domain result
    Handler-->>Client: JSON response
```

The API middleware stack is ordered as request ID, recovery, route pattern, in-flight limit, optional tracing and metrics, request logging, recovery again (so that logs and metrics see the 500 of a panic), security headers, CORS, body limit, and CSRF. The `/api/v1` router then applies rate limits and tenant resolution; authentication and active-membership checks are route-specific, so public catalog and webhook routes remain unauthenticated.

## Deployment Architecture

The active production workflow is `.github/workflows/deploy.yml`. On a push to `main`, it runs Go tests, builds Linux/amd64 `api`, `worker`, and `migrate` binaries, uploads them over SSH to `/opt/toko-api/bin/*.new`, and runs `deploy/release.sh` on the host: it applies the migrations using the host's `.env`, keeps the running binaries as `bin/*.prev`, activates the new ones, restarts the `toko-api` and `toko-worker` systemd services, and checks `/health/ready` and both services. When a check fails it puts the previous binaries back and the run fails. Migrations are backward compatible and are not rolled back (RUNBOOK, "Release and rollback").

The repository also contains a separate Kubernetes deployment path under `deploy/k8s/`; it is not invoked by the production workflow and must be run manually. Build and publish an immutable image, substitute its tag in `migrate-job.yaml`, `deployment.yaml`, and `worker.yaml`, run the migration Job to completion, then apply the API and worker Deployments. The image embeds migrations and exposes `/app/api`, `/app/worker`, and `/app/migrate`.

Both paths expect PostgreSQL and Redis configuration from the deployment environment. Choose one path for an environment and keep its migration and application artifacts on the same release.

## Key Integrations

| System | Purpose | Adapter |
|--------|---------|---------|
| **Midtrans** | Payment gateway | `internal/payment` |
| **Xendit** | Payment gateway (alt) | `internal/payment` |
| **RajaOngkir** | Shipping rates + tracking | `internal/shipping` |
| **SMTP** | Transactional email (order, payment, shipment, return and alert mail sent by `cmd/worker` from the `email-delivery` queue; account and newsletter mail sent by the API in the background) | `internal/common` (SMTPSender), `internal/mail` (wording), `internal/notify` (EmailWorker) |
| **Web Push services** (FCM, Mozilla, WNS, Apple) | VAPID web push from the `push-delivery` queue and `POST /push/send-test` | `internal/push` (WebPushSender, SSRF-safe client from `common.NewOutboundHTTPClient`) |
| **Prometheus** | Metrics export | `internal/obs` |
| **OpenTelemetry** | Distributed tracing | `internal/obs` |

## Cross-Cutting Concerns

| Concern | Implementation |
|---------|---------------|
| Authentication | HS256 JWT access tokens plus PostgreSQL-backed refresh sessions via `lestrrat-go/jwx` |
| Multi-tenancy | Header/subdomain resolver + membership middleware + tenant role permissions (`internal/rbac`); platform-global admin resources stay behind the global `users.roles` admin check |
| Rate limiting | Redis sliding-window (global, IP, user, login) |
| Idempotency | Redis-backed `Idem` middleware |
| Circuit breaking | `internal/resilience` for payment providers (`payment-midtrans`, `payment-xendit`), shipping quotes (`shipping-rates`), shipment tracking (`shipping-track`), outbound webhooks (`webhook-delivery`) and the API's Redis client (`redis`). Payment intents and refunds are never sent twice by the client (`internal/payment/httpclient.go`) |
| Timeouts | Server: `HTTP_*_TIMEOUT_SEC`; streams extend the write timeout with `httpserver.KeepOpen`. Providers: 15 s per call. Redis: 2 s to connect, 1 s per command |
| Loss of Redis | The API keeps serving; RUNBOOK, "Redis outage", lists the effect on each feature |
| Audit trail | Sampled HTTP recorder on selected auth/admin routes writing to `audit_logs` |
| Observability | Prometheus counters/histograms, OTLP traces, zerolog |
| Graceful shutdown | API: readiness off → drain → close the port → finish requests → close Redis and PostgreSQL. Worker: take no task → finish running ones → hand back the rest (RUNBOOK, "Shutdown") |
