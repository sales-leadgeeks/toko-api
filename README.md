# Toko API

Backend of a web shop that can serve several stores: catalog, cart, checkout, payments, shipping,
returns, support, loyalty and administration. Written in Go, with PostgreSQL and Redis. The
storefront and the admin pages live in another repository.

## Documentation

| Read | For |
|---|---|
| [openapi.yaml](openapi.yaml) | Every endpoint. Tests compare it with the router and with real answers. |
| [docs/QUICK_START_FRONTEND.md](docs/QUICK_START_FRONTEND.md) | The first steps for a frontend, with [types](docs/types.ts) and [HTTP examples](docs/API_EXAMPLES.http) |
| [docs/contracts/README.md](docs/contracts/README.md) | The API by topic, with examples |
| [docs/WEB_HANDOFF.md](docs/WEB_HANDOFF.md) | API changes the storefront should adopt |
| [docs/DESIGN.md](docs/DESIGN.md) | Rules all endpoints follow: answers, errors, sign-in, stores, limits |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Programs, packages, data, jobs and events |
| [docs/adr](docs/adr/README.md) | Why it is built this way |
| [docs/PRD.md](docs/PRD.md), [docs/ROADMAP.md](docs/ROADMAP.md) | What the product does, and what is open |
| [docs/ops/RUNBOOK.md](docs/ops/RUNBOOK.md) | Operation: release, incidents, jobs, migrations |
| [docs/ops/DISASTER_RECOVERY.md](docs/ops/DISASTER_RECOVERY.md), [SLO.md](docs/ops/SLO.md), [DATA_PROTECTION.md](docs/ops/DATA_PROTECTION.md), [QUERY_TUNING.md](docs/ops/QUERY_TUNING.md) | Backup and restore, targets and alerts, personal data, performance |
| [docs/OPERATOR_TODO.md](docs/OPERATOR_TODO.md) | Tasks only a person with access to production can do |
| [AGENTS.md](AGENTS.md) | Conventions for code, tests and commits |

## Run it locally

You need Docker and the Go version named in `go.mod`.

```bash
cp .env.example .env
docker compose up -d            # PostgreSQL 16 and Redis 7
make migrate-up                 # create the schema; reads DATABASE_URL from .env
go run ./cmd/tools/seeder       # optional: demo data
make dev                        # API on :8080, restarts when code changes
go run ./cmd/worker             # in another terminal: mail, push, webhooks, jobs
```

The demo data has the accounts `admin@toko.com` and `budi@example.com` with the password
`password123`. Never run the seeder against a real database.

- Without `RAJAONGKIR_API_KEY`, the API uses fixed shipping prices while `APP_ENV=development`.
- Set `PAYMENT_PROVIDER=stub` to get payment links without a payment provider.
- Without a trace collector on your machine, set `OBS_ENABLE_TRACING=false` to avoid export errors in the log.
- `make dev-e2e` starts the API with fixed shipping prices, for the end-to-end tests of the storefront.

`make test` and `make lint` check a change. [AGENTS.md](AGENTS.md) explains the tests that need a database.

## Features that are off by default

These are built and tested, but a new installation does not use them. Each is an environment
variable that is `false` until you set it. Settings marked with **W** must have the same value for
the API and the worker. [OPERATOR_TODO.md](docs/OPERATOR_TODO.md) says what to do before switching one on.

| Variable | What it adds |
|---|---|
| `ORDER_EVENTS_ENABLED` | Live order status as server-sent events |
| `SUPPORT_CHAT_ENABLED` | Live messages in support tickets |
| `RECOMMENDATIONS_V2_ENABLED` **W** | Recommendations from orders and product views |
| `EXPERIMENTS_ENABLED` | Feature flags and experiments per store |
| `CART_REMINDERS_ENABLED` **W** | Reminders of carts customers left, and a weekly limit for them and for alert mail |
| `LOYALTY_PROGRAM_ENABLED` **W** | Points for delivered orders, by the rules of the store. `LOYALTY_PROGRAM_STORES` **W** names the stores that may use it (default: the default store). |
| `REFERRALS_ENABLED` **W** | Points for inviting customers; needs the loyalty program |
| `BUNDLES_ENABLED` | A lower price for products bought together |
| `QUANTITY_PRICING_ENABLED` | Lower unit prices for larger quantities |
| `NEWSLETTER_DOUBLE_OPT_IN` | New subscribers confirm their address |
| `STAFF_2FA_ENABLED` | Two-factor sign-in for staff; needs `TWO_FACTOR_ENCRYPTION_KEY` |
| `MEDIA_STORAGE_ENABLED` **W** | Image uploads to an S3-compatible bucket; needs `MEDIA_S3_*` and `MEDIA_PUBLIC_BASE_URL` |
| `VOUCHER_RESERVE_AT_CHECKOUT` | A voucher use counts when the order is created, not when it is paid |
| `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY` | `POST /checkout` refuses requests without an `Idempotency-Key` |
| `WORKER_JOBS_ENABLED` | The periodic jobs of the worker. **Switch it on in production:** without it, unpaid orders keep their stock and shipments are not tracked. |

The first twelve are also in `features` of `GET /api/v1/storefront/config`, so the storefront can
hide what is off. An endpoint that belongs to one of them answers `404 FEATURE_DISABLED` while it is
off, an image upload `503 STORAGE_UNAVAILABLE`. Web push is off until its keys are set, and mail until `SMTP_HOST` is set.

## Configuration

Settings are environment variables. `.env.example` has the common ones, `internal/config` and
`internal/app` read them all. With `APP_ENV=production` the programs refuse to start with
unsafe settings: a short `JWT_SECRET`, `REFRESH_COOKIE_SECURE` off, a payment sandbox, mock
shipping, no `SMTP_HOST` (unless `NOTIFY_EMAIL_ENABLED=false`), or `PUBLIC_BASE_URL` or
`CORS_ALLOWED_ORIGINS` without `https`.

**Payment.** `PAYMENT_PROVIDER` takes new payments. `midtrans` (default) needs `MIDTRANS_SERVER_KEY`,
which also verifies its callbacks. `xendit` needs `XENDIT_SECRET_KEY` and `XENDIT_CALLBACK_TOKEN`; the
API does not start without the token. `PAYMENT_BANK_NAME`, `PAYMENT_BANK_ACCOUNT_NAME`,
`PAYMENT_BANK_ACCOUNT_NUMBER` and `PAYMENT_QR_URL` are shown to customers who pay by transfer.

**Shipping.** The server sets the price of shipping. The quote endpoint, `POST /checkout/draft` and
`POST /checkout` use the same prices.

| Variable | Default | Meaning |
|---|---|---|
| `SHIPPING_DEFAULT_WEIGHT_GRAM` | `1000` | Weight of a unit that has none of its own. A cart where no line has a weight is one parcel of this weight. |
| `SHIPPING_COURIERS` | `jne` | Couriers to offer, separated by commas |
| `SHIPPING_QUOTE_CACHE_TTL` | `15m` | How long a quote stays in Redis; `0` switches the cache off |
| `SHIPPING_WEBHOOK_SECRET` | none | Couriers send it in `X-Webhook-Secret`. Without it their callbacks are refused outside development. |

**Mail.** Without `SMTP_HOST` a development server starts with a warning and sends nothing, not
even password reset links.

```bash
SMTP_HOST=smtp.example.com
SMTP_PORT=587                          # 465 with SMTP_IMPLICIT_TLS=true
SMTP_USERNAME=...                      # leave out for a relay without sign-in
SMTP_PASSWORD=...
SMTP_FROM=no-reply@toko.example
PUBLIC_BASE_URL=https://toko.example   # the storefront; links in mails start with it
```

The API sends account and newsletter mail itself. The worker sends mail and pushes about orders,
payments, shipments, returns, carts and product alerts, so give both programs the same `SMTP_*`,
`PUBLIC_BASE_URL` and `PUSH_VAPID_*` settings. `NOTIFY_EMAIL_TOPIC_<TOPIC>=false` switches one mail off,
for example `NOTIFY_EMAIL_TOPIC_RETURN_APPROVED=false`.

**Web push.** `make vapid-keys` prints a key pair. Set both keys or none: one key alone, or a pair
that does not belong together, is a startup error. Keep the pair, because a new one ends every
subscription of a browser.

```bash
PUSH_VAPID_PUBLIC_KEY=...     # browsers get it from GET /api/v1/push/vapid-key
PUSH_VAPID_PRIVATE_KEY=...    # secret
PUSH_VAPID_SUBJECT=mailto:ops@toko.example   # default: NOTIFY_FROM_EMAIL
```

Without keys, `GET /push/vapid-key` and `POST /push/send-test` answer `503 PUSH_DISABLED`. The other `PUSH_*`
settings are explained in `.env.example`.

## Database migrations

`cmd/migrate` contains the SQL files of `migrations/`, so a build always brings the schema its code
expects.

```bash
make migrate-up        # apply everything pending
make migrate-version   # show the current version
make migrate-down      # roll back one migration
```

A migration that fails leaves the schema "dirty", and the next run stops with an error. The
[runbook](docs/ops/RUNBOOK.md) describes, by migration, how to continue.

## Deployment

A push to `main` runs `.github/workflows/deploy.yml`: tests, build, upload, and `deploy/release.sh` on
the host, which puts the previous release back when the new one is not healthy. See
[Release and rollback](docs/ops/RUNBOOK.md#release-and-rollback).

`deploy/k8s` is a second way, which no workflow uses. The image has `/app/api`, `/app/worker` and
`/app/migrate`. Replace `RELEASE_TAG` in the manifests with the tag of the image, then:

```bash
kubectl create -f deploy/k8s/migrate-job.yaml
kubectl wait --for=condition=complete --timeout=300s job -l app=backend-toko-migrate
kubectl apply -f deploy/k8s/deployment.yaml -f deploy/k8s/worker.yaml -f deploy/k8s/hpa.yaml
```

Migrations are a Job and not an init container: every pod would run its init container, and several
migrations at once get in each other's way.

## Monitoring and load tests

- The API serves `/metrics` (protected by `METRICS_TOKEN` when it is set), `/health/live` and
  `/health/ready`. The worker serves `/metrics` and `/health/live` on `WORKER_METRICS_ADDR` (default `127.0.0.1:8081`).
- Prometheus rules are in `deploy/prometheus`, Grafana dashboards in `deploy/grafana/dashboards`. Load
  them into your own installation.
- Traces of the API go to `OBS_OTLP_ENDPOINT` as OTLP over HTTP. `OBS_ENABLE_TRACING=false` switches them off.
- Load tests are in [perf](perf/README.md), failure drills in [perf/chaos](perf/chaos/README.md).
