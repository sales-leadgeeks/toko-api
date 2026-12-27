# Runbook

## Incident Tiers & Escalation
- HighErrorRate/HighLatency -> Sev2; BreakerOpenTooLong -> Sev2; DLQSizeHighCrit -> Sev1.

## P1 -- Payment Failover

### Trigger
- The circuit breaker of a payment provider opens: alert `PaymentCircuitOpen` (`breaker_state{target="payment-midtrans"}` or `payment-xendit` is not 0).
- `/health/ready` does not check providers.

### Impact
- `POST /checkout` still creates orders, without a payment link; `POST /payments/intent` fails until the provider answers again, and the customer can retry it. Existing paid orders are unaffected.
- Refunds that were sent keep an unknown outcome and are looked up at the provider before they are sent again.

### Diagnosis
1. Check provider status page / Midtrans dashboard.
2. Inspect toko_http_request_duration_ms for /checkout -> p99 spike.
3. Check `breaker_state{target=~"payment-.*"}` in Prometheus: 0 closed, 1 open, 2 trying again. Logs: `breaker_transition`.
4. Check the recent deploy or configuration change for payment credentials.

### Mitigation
- Immediate: Disable checkout at the storefront or ingress while the provider is unavailable; this repository has no runtime `PAYMENT_ENABLED` flag.
- Failover: If a secondary provider is configured (e.g., Xendit), update `PAYMENT_PROVIDER=xendit` and its credentials (`XENDIT_SECRET_KEY` and `XENDIT_CALLBACK_TOKEN`; the API does not start without the token), then roll out the change.
- Workaround: Instruct users to use bank transfer (VA) which may route through different integration path.

### Resolution
- Root-cause: provider outage / bad credentials / rate limit.
- Reset circuit: an open breaker lets one request through after `CB_PAYMENT_OPEN_SEC` (30) and closes when it succeeds. It opens when at least `CB_PAYMENT_FAILURE_RATE_THRESHOLD` (0.5) of `CB_PAYMENT_MIN_REQUESTS` (20) calls end without an answer or with a 5xx; refusals (4xx) do not count. Restart the API for an immediate reset.
- Verify that a smoke checkout succeeds before restoring normal traffic.

### Postmortem Template
- Timeline (UTC): detection -> mitigation -> resolution.
- Affected users / revenue impact.
- Action items: circuit tuning, provider SLA negotiation, secondary provider testing.

---

## P2 -- Flash Sale Exhaustion

### Trigger
- An admin notices that a campaign sold out early. There is no metric or alert for it.

### Impact
- Campaign shows "Sold Out" prematurely or before scheduled end.
- Customer complaints / support tickets spike.

### Diagnosis
1. GET /api/v1/admin/flash-sales/{id} -> check items[].stock vs items[].stockLimit.
2. Query orders table for flash_sale_id = campaign ID; count paid orders per item.
3. Check for race condition: concurrent checkout requests exceeded stock reservation (review checkout service reservation logic).

### Mitigation
- Extend stock (if inventory allows): PATCH /admin/flash-sales/{id} with updated items[].stockLimit.
- Pause campaign: PATCH /admin/flash-sales/{id} with status: ENDED to stop new orders.
- Communicate: Post banner on storefront; notify waitlist if feature exists.

### Resolution
- If oversold: decide honour / refund per business policy.
- If undersold (bug): fix reservation logic (optimistic lock / Redis atomic decr), redeploy.
- Re-open campaign with corrected stock if within schedule.

### Postmortem Template
- Timeline (UTC).
- Units oversold/undersold per SKU.
- Revenue impact & customer comms sent.
- Action items: load test flash-sale path, add chaos test for concurrent reservation.

---

## P3 -- Tenant Onboarding

### Trigger
- New tenant row inserted via admin API or migration; tenant record exists but storefront returns 404 / no products.

### Impact
- Tenant cannot access admin; storefront shows "Store not found" on subdomain.

### Diagnosis
1. SELECT * FROM tenants WHERE slug = '<tenant-slug>' -> verify status = 'active', domain set.
2. Check DNS: dig <tenant-slug>.toko.com -> CNAME to wildcard cert target.
3. Verify tenant_resolver middleware logs: X-Tenant-ID header / subdomain extraction.
4. Check Redis cache: the configured tenant cache prefix contains the expected tenant mapping.

### Mitigation
- DNS propagation: Wait TTL (typically 60-300s); flush local DNS.
- Cache invalidation: restart API pods or evict the affected tenant cache keys directly; there is no public cache-flush endpoint.
- Status correction: PATCH /admin/tenants/{id} with status: active if stuck in pending.

### Resolution
- Ensure migration 000018+ seeds default tenant correctly.
- Add health endpoint /health/tenant/<slug> for automated verification.
- Document required DNS records in onboarding checklist.

### Postmortem Template
- Timeline (UTC).
- Root cause: DNS / cache / DB status / middleware config.
- Tenants affected.
- Action items: automated tenant verification job, onboarding runbook in admin UI.

---

## DLQ Replay
- Gunakan endpoint admin replay per-id atau batch (kind); pastikan root cause diatasi sebelum replay massal.
- Kinds: `webhook-delivery`, `email-delivery`, `push-delivery` (`GET /api/v1/admin/queue/dlq?kind=email-delivery`).
- `email-delivery` / `push-delivery` payloads are only `{eventId, topic}`; the worker re-renders recipient and copy from `domain_events` on replay, so replay is safe and sends to the rightful recipient. `lastError` is redacted (failure class, SMTP code, relay host or push-service host); the full error is in the worker logs (search by `event_id`).
- Email tasks land in the DLQ after `QUEUE_MAX_ATTEMPTS` for transient SMTP failures (network, 4xx). Invalid recipients and 5xx RCPT replies are dropped with a `Warn` log instead (retrying cannot succeed). Push tasks: transport errors, 429, 5xx and server-side send errors (e.g. VAPID keys the push library cannot use) retry and then dead-letter, never pruning; 404/410 and unusable subscription keys prune the subscription; other 4xx, and push hosts that resolve to an address the outbound SSRF guard refuses, are dropped with a `Warn` log (`push send failed; not retrying`, with `push_host`) and the subscription is kept. That last case means the worker's DNS is answering with a blocked range (DNS64/NAT64 `64:ff9b::/96`, service-mesh VIPs in `240.0.0.0/4`, fake-IP proxies in `198.18.0.0/15`); fix the worker's egress/DNS, not the subscriptions. A task that reached at least one of the user's devices is done (not retried for the failed ones). Email/push tasks keep their dedup key for `OUTBOX_RELAY_MAX_AGE_SEC` (not `IDEMPOTENCY_TTL_SEC`) while queued or retrying and again after completion, so outbox re-dispatches do not queue or send them again even when the worker is backlogged.
- Email and push are delivered only when `cmd/worker` runs with `SMTP_*` (and `PUSH_VAPID_*`) set.

## Outbox relay (undispatched domain events)
- `domain_events.dispatched_at IS NULL` means fan-out (webhook scheduling, in-app notification, email/push enqueue) has not completed. `cmd/worker` re-dispatches such rows older than `OUTBOX_RELAY_MIN_AGE_SEC` (30) and younger than `OUTBOX_RELAY_MAX_AGE_SEC` (86400) every `OUTBOX_RELAY_INTERVAL_SEC` (15), up to `OUTBOX_RELAY_MAX_ATTEMPTS` (10). Replicas share one sweep per interval: each tick tries a non-blocking Redis lease `lock:outbox:relay` (TTL 0.9 x interval, never released early) and skips the sweep when another replica holds it, so `MAX_ATTEMPTS` x interval (~150s by default) is the retry budget regardless of replica count. This assumes a sweep finishes within the lease; a sweep slower than 0.9 x interval can overlap another replica's sweep. That is safe (fan-out is idempotent per event) but may count two attempts for one round and shorten the budget, so raise `OUTBOX_RELAY_INTERVAL_SEC` if sweeps are slow.
- Stuck events: `SELECT id, topic, occurred_at, dispatch_attempts, last_dispatch_error FROM domain_events WHERE dispatched_at IS NULL ORDER BY occurred_at DESC LIMIT 50;`. After fixing the cause (usually Redis), reset the counter to let the relay retry: `UPDATE domain_events SET dispatch_attempts = 0 WHERE id = '<id>';` (only events younger than the max age are swept).
- Rows written before migration 000047 or by old binaries during a rollout get `dispatched_at = now()` from the column default and are never re-dispatched.

## Migrations 000047 / 000048 (outbox columns, notifications unique index)
- 000047 adds `domain_events.dispatched_at` (`DEFAULT now()`), `dispatch_attempts`, `last_dispatch_error` and `notifications.event_id`. Each `ALTER` runs in its own explicit transaction with `SET LOCAL lock_timeout = '5s'`; both are metadata-only (no rewrite, no backfill). golang-migrate marks version 47 dirty *before* running the file, so **any** failure (a lock timeout on either `ALTER`, a dropped connection) leaves version 47 dirty and retries (including the k8s migrate Job's `backoffLimit`) fail with `Dirty database version 47`. Recovery is always: `./bin/migrate.new force 46`, then `up` again (the `IF NOT EXISTS` clauses skip whatever committed).
- 000048 builds `uq_notifications_event_user` with `CREATE UNIQUE INDEX CONCURRENTLY` (never blocks reads or writes). If the build fails or is interrupted, version 48 is dirty and Postgres may leave an INVALID index: run `./bin/migrate.new force 47`, then `psql "$DATABASE_URL" -c 'DROP INDEX CONCURRENTLY IF EXISTS uq_notifications_event_user;'`, then `up` again. Check validity with `SELECT indisvalid FROM pg_index WHERE indexrelid = 'uq_notifications_event_user'::regclass;`.
- The new binaries need both versions: `InsertDomainEvent` names the new columns and `CreateNotification` uses `ON CONFLICT (event_id, user_id) WHERE event_id IS NOT NULL`. Do not restart api/worker on the new binaries until version 48 is clean (`deploy.yml` already restarts only after a successful migration).
- Rollback order: roll the api/worker binaries back **first**, then `migrate down` (48, then 47). Running `down` under the new binaries breaks event inserts.
- Rollback strands queued work: the old worker does not consume `email-delivery` / `push-delivery` tasks and has no outbox relay. Either drain first (stop the api, let the new worker run until `GET /api/v1/admin/queue/stats?kind=email-delivery` and `?kind=push-delivery` show nothing ready or in flight and `SELECT count(*) FROM domain_events WHERE dispatched_at IS NULL` is 0, then roll back) or accept that those emails/pushes are lost. Tasks left in Redis stay there; re-deploying the new worker later delivers them (only events younger than `OUTBOX_RELAY_MAX_AGE_SEC` are re-dispatched).

## Scaling
- Tambah replicas API/worker; pantau queue_depth & webhook latency p95.

## Shutdown
On `SIGTERM` (systemd stop and restart, Kubernetes) both processes finish what they do. A second signal ends them at once.

- **API:** `/health/ready` answers `503` while requests are still served for `API_SHUTDOWN_DRAIN_SEC` (5; 0 in development), then the port closes. Requests in flight get `API_MAX_SHUTDOWN_GRACE_SEC` (30) to finish; what is left is cancelled. Redis and PostgreSQL connections close last.
- **Worker:** it takes no new task. Running tasks get `WORKER_SHUTDOWN_GRACE_SEC` (25) to finish; what is left is cancelled and returned to the queue without counting the attempt. Periodic jobs stop after the current step and log `status=interrupted`; the next run repeats it.
- The process manager must wait longer than that: `TimeoutStopSec` of at least 45 (systemd default: 90), `terminationGracePeriodSeconds: 45` in `deploy/k8s`.

## Release and rollback
A push to `main` runs `.github/workflows/deploy.yml`. It uploads the binaries and runs `deploy/release.sh` on the host:

1. `migrate.new up`. **When it fails, nothing else changes**: the running release keeps running. The reason is in `/opt/toko-api/bin/migrate.log` on the host, not in the public workflow log. Recover as described for the migration, then run the workflow again.
2. The running binaries are kept as `bin/*.prev`, the new ones are activated and both services restart.
3. `/health/ready` must answer `200` within 60 s, and both services must stay active, without a restart by systemd, for another 15 s.
4. When step 2 or 3 fails, `bin/*.prev` is put back, the services restart and are checked again. The workflow run fails either way. The rejected binaries stay as `bin/*.failed` until the next successful release; `journalctl -u toko-api -u toko-worker` has the reason.

**Migrations are not rolled back.** By policy a migration only adds to the schema, so the previous release works with the new schema: add columns with a default or nullable, never rename or drop something the previous release uses, and remove it one release later.

**The run says that the previous release is not healthy either (exit code 2).** The cause is not the release: check PostgreSQL (`/health/ready` is `503` without it) and Redis (the API does not start without it).

**Roll back by hand**, for example when an error shows up hours later:
```sh
cd /opt/toko-api
for b in api worker migrate; do cp -p bin/$b.prev bin/$b.tmp && mv bin/$b.tmp bin/$b; done
sudo systemctl restart toko-api toko-worker
curl -fsS -o /dev/null -w '%{http_code}\n' "http://127.0.0.1:$(sed -n 's/^PORT=//p' .env | tail -1 | grep . || echo 8080)/health/ready"
```
Then revert the commit on `main`, or the next push releases it again.

**Settings** (GitHub environment `production`): `DEPLOY_HEALTH_PORT` when the API's port is not `PORT` of `/opt/toko-api/.env` (default 8080); `DEPLOY_KNOWN_HOSTS` with the host's public keys (`ssh-keyscan -p <port> <host>`, compared with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the host). The deploy user needs `sudo systemctl restart` and `is-active` for both services, as before, and `curl` or `wget` on the host.

## Redis outage
The API and the worker need Redis to **start**: a wrong `REDIS_URL` then fails the deploy instead of running without it. An outage **later** stops neither. Alerts: `RedisUnavailable`, `RedisCommandErrors`, `LockFailOpen`, `IdempotencyFailOpen`.

Commands wait at most 2 s for a connection and 1 s for an answer (`dial_timeout`, `read_timeout` and `write_timeout` in `REDIS_URL` change that). After three failures the API stops asking and tries again every 3 s (`breaker_state{target="redis"}`), so requests stay fast.

| Use | While Redis is away | Afterwards |
|---|---|---|
| Catalog, analytics and shipping quote cache | Read from PostgreSQL or the carrier; slower, more load | Fills again |
| Rate limits, login limit included | Off | On; counts start at zero |
| `Idempotency-Key` on carts, cancel, returns, payment intent | Off (`toko_idempotency_fail_open_total`): a repeated request is handled again | On |
| `Idempotency-Key` on checkout | Works: it is kept on the order | |
| Lock on payment intents | Off (`toko_lock_fail_open_total`): two simultaneous requests may create two intents; only one can settle the order | On |
| Payment callbacks | `503 REPLAY_STORE_ERROR`; the order stays unpaid here | The provider sends them again: [Midtrans](https://docs.midtrans.com/reference/best-practices-to-handle-notification) up to five times after a `503`, [Xendit](https://docs.xendit.co/webhook/delivery-attempts-and-retries) up to six times. After an outage of more than two minutes, do step 3 below |
| Courier callbacks | `500`; the courier sends them again, and `shipment_tracking` polls the carrier | |
| Emails, pushes, outbound webhooks | Not queued; the event stays in `domain_events` | The outbox relay queues it at its next sweep (15 s). It makes no attempt while Redis is away, so none is used up; events older than `OUTBOX_RELAY_MAX_AGE_SEC` (24 h) are skipped |
| Worker queues | The worker keeps running and tries again every 0.2 to 5 s | Goes on; tasks that were under way run again after `QUEUE_VISIBILITY_TIMEOUT_SEC` |
| Periodic jobs and outbox relay | Do not run: each run needs its lock (`status=error`) | Run at the next interval |
| `/health/ready` | `200` with `"redis":"unavailable"`: the instance still serves the shop | `"redis":"ok"` |

What to do:
1. `redis-cli -u "$REDIS_URL" ping`, `systemctl status redis`, memory (`OOM command not allowed` means `maxmemory` is reached).
2. Restart Redis. The API and the worker reconnect by themselves.
3. After more than two minutes, compare the provider's dashboard with orders in `PENDING_PAYMENT`. For a payment that is settled there, send its notification again from the dashboard, or confirm it with `POST /api/v1/admin/orders/{id}/confirm-payment`. Do it before `JOB_CHECKOUT_EXPIRY_GRACE_SEC` (10 minutes after the payment deadline) ends, or set `WORKER_JOBS_ENABLED=false` meanwhile: a payment that arrives for an expired order has to be refunded.
4. If Redis came back empty, see [DISASTER_RECOVERY.md](DISASTER_RECOVERY.md#redis).

## Worker metrics
The worker serves `/metrics` and `/health/live` on `WORKER_METRICS_ADDR` (default `127.0.0.1:8081`, `off` for none). A port that is taken is logged as an error and does not stop the worker. In Kubernetes use `:8081` (`deploy/k8s/worker.yaml`). The API serves `/metrics` on its own port; do not publish either to the internet.

- `worker_job_last_success_timestamp_seconds`, `worker_job_interval_seconds`, `worker_job_runs_total`, `worker_job_duration_seconds`, `worker_job_items_total` by `job`: `checkout_expiry`, `shipment_tracking`, `search_alerts`, `low_stock`, `cart_reminders`, `loyalty`, `recommendation_pairs`, `housekeeping`, `outbox_relay`, `product_sales_refresh` (worker) and `product_alerts`, `product_alert_emails` (API).
- `PeriodicJobStalled`: a job has not succeeded for five intervals. Read its log lines (`"job":"<name>"`), then check Redis (the lock) and PostgreSQL.
- `PeriodicJobsMissing`: no process reports `checkout_expiry`: the worker is down or not scraped, or `WORKER_JOBS_ENABLED` is `false`.
- `PeriodicJobItemErrors`: runs succeed but skip items with errors.
- Rules: `deploy/prometheus/alerts*.yml`; dashboard: `deploy/grafana/dashboards/jobs.json`. Check changes with `promtool test rules deploy/prometheus/alerts_test.yml`.

## Deploy prerequisite: courier webhook secret
- `POST /api/v1/webhooks/shipping/{courier}` advances shipment and order status, so it is authenticated with a shared secret: set `SHIPPING_WEBHOOK_SECRET` in the API deploy config (Kubernetes secret / environment) and give the same value to each courier, who must send it in the `X-Webhook-Secret` header.
- Without the secret the API accepts courier webhooks only when `APP_ENV=development` (one warning log per request) and answers `401 UNAUTHORIZED` in every other environment, so a staging/production deploy without it rejects all courier callbacks.
- The API logs `SHIPPING_WEBHOOK_SECRET is not set: courier webhooks are rejected outside development` at startup whenever it is unset. `APP_ENV` defaults to `development`, so treat that warning on a deployed instance as a misconfiguration (set `APP_ENV` and the secret).
- Rotation: deploy the new value to the API and the courier at the same time; requests with the old value get `401` until the courier switches (couriers retry failed callbacks).

## Deploy prerequisite: Xendit callback token
- `POST /api/v1/webhooks/payment/xendit` accepts a callback only when its `x-callback-token` header equals `XENDIT_CALLBACK_TOKEN` (Xendit dashboard: Settings, Webhooks, verification token). With `PAYMENT_PROVIDER=xendit` the API refuses to start without the variable: `XENDIT_CALLBACK_TOKEN is required when PAYMENT_PROVIDER=xendit`. The worker starts without it.
- With another active provider the variable is optional; every Xendit callback is then answered `401 INVALID_SIGNATURE`. Keep it set while old Xendit invoices can still be paid.
- Set it before the release is deployed: `docs/OPERATOR_TODO.md` OP-03.
- Rotation: change the token in the dashboard and in the API environment at the same time and restart the API. Callbacks sent in between get `401` and are retried by Xendit.

## Expired stock reservations
- There is no separate reservation sweep: unpaid orders are expired, and their stock and flash-sale quota released, by the worker's `checkout_expiry` periodic job once the payment deadline plus `JOB_CHECKOUT_EXPIRY_GRACE_SEC` has passed (see "Periodic jobs"). The job only runs with `WORKER_JOBS_ENABLED=true` (default `false`); until it is enabled, abandoned `PENDING_PAYMENT` orders keep their stock reserved (checkout no longer sweeps expired reservations). `RESERVATION_SWEEP_INTERVAL_SEC` / `RESERVATION_SWEEP_BATCH` no longer exist.

## Migration 000040 lock timeout
Migration `000040_flash_sale_order_items_item_index` builds `idx_flash_sale_order_items_item` with a plain `CREATE INDEX` under `SET LOCAL lock_timeout = '5s'`. `deploy.yml` runs it while the old api/worker still serve checkout traffic, so a long settlement transaction on `flash_sale_order_items` can make it time out.
- Symptom: the deploy job fails with `up: migration failed: canceling statement due to lock timeout`; any later `up` reports `Dirty database version 40. Fix and force version.`. The restart steps do not run, so the old binaries keep serving. No index is left behind (the whole file runs in one implicit transaction).
- Recovery on the host: `./bin/migrate.new force 39` (or `./bin/migrate force 39`; both work), then re-run the deploy workflow off-peak. If you run `./bin/migrate.new up` by hand instead, finish the remaining deploy steps too: `mv bin/api.new bin/api && mv bin/worker.new bin/worker && mv bin/migrate.new bin/migrate`, then `sudo systemctl restart toko-api toko-worker`.
- Do **not** use `./bin/migrate up`: `deploy.yml` renames `migrate.new` to `migrate` only after a successful migration, so after a failed deploy `bin/migrate` is the old binary, which embeds migrations only up to 39, and `up` is a silent no-op.

## Migrations 000041/000042 (analytics)
`deploy.yml` runs `./bin/migrate.new up` before it restarts `toko-api`/`toko-worker`, so both migrations execute while the old binaries serve checkout traffic.

### 000041 `idx_carts_tenant_created` (CREATE INDEX CONCURRENTLY)
The up file is a single `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_carts_tenant_created ON carts(tenant_id, created_at)` statement (golang-migrate sends a single-statement file without `BEGIN`, which `CONCURRENTLY` requires). It does not block cart writes, but it waits for every transaction that is already open when it starts, so a stuck long transaction makes it hang rather than fail.
- Symptom: the deploy job fails with `up: migration failed: ...` (for example `canceling statement due to statement timeout`, or a deadlock/cancel), and any later `up` reports `Dirty database version 41. Fix and force version.`. A failed concurrent build can leave an **INVALID** `idx_carts_tenant_created` behind; a later `IF NOT EXISTS` would then silently skip it and keep the unusable index.
- Recovery on the host, in this order:
  1. `psql "$DATABASE_URL" -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_carts_tenant_created'` (removes an INVALID leftover; check with `SELECT indisvalid FROM pg_index WHERE indexrelid = 'idx_carts_tenant_created'::regclass`).
  2. `./bin/migrate.new force 40`.
  3. Re-run the deploy workflow (off-peak if a long transaction caused it).

### 000042 drop `mv_sales_daily` / `mv_top_products`
The file starts with `SET LOCAL lock_timeout = '5s'; SET LOCAL statement_timeout = '120s';`. `DROP MATERIALIZED VIEW` takes `ACCESS EXCLUSIVE` on views the old binaries' `/api/v1/analytics/*` endpoints still read, so a long read can make it time out.
- Symptom: `up: migration failed: canceling statement due to lock timeout` (or `statement timeout`); later `up` reports `Dirty database version 42. Fix and force version.`. The whole file runs in one implicit transaction, so both views are still there and the old binaries keep working.
- Recovery on the host: `./bin/migrate.new force 41`, then re-run the deploy workflow off-peak.

For both: if you run `./bin/migrate.new up` by hand instead of re-running the workflow, finish the remaining deploy steps (`mv bin/api.new bin/api && mv bin/worker.new bin/worker && mv bin/migrate.new bin/migrate`, then `sudo systemctl restart toko-api toko-worker`). Do **not** use `./bin/migrate up` for the reason given in the 000040 section (after a failed deploy `bin/migrate` is the old binary and `up` is a silent no-op).

## Migrations 000043/000044 lock timeout
`000043_payments_partial_refunds` adds the `PARTIALLY_REFUNDED` label to `payment_status`, the `payments.refunded_amount` column and a `NOT VALID` CHECK; `000044_refunds_lifecycle` validates that CHECK and adds the refund lifecycle columns (`provider_status`, `failure_reason`, `settled_at`, `updated_at`, `attempt`, `payment_id`) to `refunds`. Every file starts with `SET LOCAL lock_timeout = '5s'`. `payments` is hot (checkout, webhooks, status polling) and `deploy.yml` runs these while the old api/worker still serve traffic, so a long transaction on `payments` or `refunds` can make them time out instead of queueing every payment query.
- Symptom: the deploy job fails with `up: migration failed: canceling statement due to lock timeout`; any later `up` reports `Dirty database version 43` (or `44`) `. Fix and force version.`. The restart steps do not run, so the old binaries keep serving. Nothing from the failing file is applied (each file runs in one implicit transaction); 000043 applied in full if the dirty version is 44.
- Recovery on the host: `./bin/migrate.new force 42` when dirty at 43, `./bin/migrate.new force 43` when dirty at 44, then re-run the deploy workflow off-peak. Same manual-finish steps as for 000040 if you run `./bin/migrate.new up` by hand.
- Do **not** use `./bin/migrate up` after a failed deploy: it is the old binary and does not embed these migrations.
- Rolling back 000043 cannot remove the `PARTIALLY_REFUNDED` enum label (PostgreSQL limitation); the down migration resets such payments to `PAID`. Re-running up is safe.
- A refund stuck with an unknown gateway outcome (`refunds.status='PENDING'`, `provider_status='UNKNOWN'`, `settled_at IS NULL`) blocks `PATCH /admin/returns/{id}` with `409 RETURN_REFUND_PENDING`. Resolve it by retrying the refund (it checks or re-sends the same gateway key), or, after confirming in the gateway dashboard that no refund exists, set the row to `status='FAILED'` by hand.

## Migrations 000045 / 000046 lock timeout
Both files start with `SET LOCAL lock_timeout = '5s';` and run while the old api/worker still serve traffic. `000045_order_status_expired` runs `ALTER TYPE order_status ADD VALUE 'EXPIRED'`; `000046_shipment_tracking_poll` adds nullable/defaulted `track_*` columns to `shipments` (metadata-only, no rewrite). Neither creates an index.
- Symptom: the deploy fails with `canceling statement due to lock timeout`; a later `up` reports `Dirty database version 45` (or `46`). The restart steps do not run, so the old binaries keep serving. Nothing is half-applied (each file is one implicit transaction).
- Recovery on the host: `./bin/migrate.new force 44` for a dirty 45, or `./bin/migrate.new force 45` for a dirty 46, then re-run the deploy off-peak. If you run `./bin/migrate.new up` by hand, finish the remaining deploy steps (`mv bin/*.new`, `sudo systemctl restart toko-api toko-worker`) as described for 000040.
- Do **not** use the old `./bin/migrate`; after a failed deploy it embeds migrations only up to 44 and `up` is a silent no-op.
- `000045` down converts `EXPIRED` orders to `CANCELLED`; the enum label itself stays (Postgres cannot drop enum values).

## Periodic jobs (worker)
`cmd/worker` runs these jobs when `WORKER_JOBS_ENABLED=true`: `checkout_expiry` (expire unpaid orders, sweep orphaned reservations), `shipment_tracking` (poll the carrier), `search_alerts` (saved searches), `low_stock` (tell staff about low stock), `cart_reminders` (carts left by customers who want a reminder; does nothing while `CART_REMINDERS_ENABLED` is off), `loyalty` (give and take back points; does nothing while `LOYALTY_PROGRAM_ENABLED` is off), `recommendation_pairs` (count the products bought and looked at together; does nothing while `RECOMMENDATIONS_V2_ENABLED` is off) and `housekeeping` (delete expired sign-in data, newsletter addresses nobody confirmed and old product views). Each tick takes the Redis lock `lock:job:<name>`, so only one worker replica runs a job at a time.

**Confirm runs.** Every run logs `"message":"job run"` with `job`, `status` (`success`/`error`/`interrupted`), `duration_ms` and `counters` (e.g. `orders_expired`, `orders_expired_silent`, `orders_expired_proof_unreviewed`, `skipped_proof_hold`, `skipped_renewed`, `no_tracking_data`, `reservations_expired`, `reservations_anomalous`, `polled`, `events_applied`, `errors`, `skipped_breaker`, `deferred_cap`, `stopped_*`). Replicas that lost the lock log `job run skipped` with `reason=lock_held` at debug level. The runner logs `jobs heartbeat` every `WORKER_HEARTBEAT_SEC` with each job's `last_run_age_sec` and `last_status`. Metrics and alerts: section "Worker metrics".

**What runs.** The first log line of the worker, `worker starting`, lists the queues and every job with its interval. With `WORKER_JOBS_ENABLED=false` another line lists the jobs that are off, as a warning when `APP_ENV=production`.

**Old Midtrans intents.** Intents created by the previous release were sent to Midtrans without an expiry, so a VA / bank-transfer intent stays payable at Midtrans for about 24 h although its local `payments.expires_at` is creation + 15 min. The job treats a `PENDING` Midtrans payment without `response.ExpirySynced` in `provider_payload` as payable until `created_at + 24 h` (+ grace), so those orders are not expired early and no wait is needed before enabling. Orders still inside that window:
```sql
SELECT count(*) FROM payments
WHERE provider = 'midtrans' AND status = 'PENDING'
  AND (provider_payload -> 'response' ->> 'ExpirySynced') IS DISTINCT FROM 'true'
  AND created_at > now() - interval '24 hours';
```
Their stock stays reserved until the window closes (at most 24 h after the deploy).

**First rollout (this release).** `WORKER_JOBS_ENABLED` defaults to `false` and `deploy/k8s/worker.yaml` pins it to `"false"`. Old API binaries settle `PAID` callbacks with an unconditional update, which would move an order the worker just expired back to `PAID` after its stock was returned (oversell). So:
1. Deploy the release with jobs disabled. With `deploy.yml` (systemd) both services restart on the new binaries in the same step; with k8s wait until `kubectl rollout status deployment/backend-toko` reports every API pod on the new image.
2. Check the backlog size:
   ```sql
   -- unpaid orders that will expire on the first tick (deadline + 10 min grace passed;
   -- old Midtrans intents count as payable for 24 h, see above; proof holds not applied)
   SELECT o.tenant_id, count(*) FROM orders o
   WHERE o.status = 'PENDING_PAYMENT'
     AND COALESCE(
           (SELECT max(CASE WHEN p.provider = 'midtrans' AND p.status = 'PENDING'
                             AND (p.provider_payload -> 'response' ->> 'ExpirySynced') IS DISTINCT FROM 'true'
                            THEN GREATEST(p.expires_at, p.created_at + interval '24 hours')
                            ELSE p.expires_at END)
            FROM payments p WHERE p.order_id = o.id),
           o.created_at + interval '15 minutes') + interval '10 minutes' < now()
   GROUP BY 1;
   -- of those, silent (no customer notification): deadline older than 24 h
   -- (same query with "< now() - interval '24 hours'"); orders with a payment proof are never silent
   -- shipments the tracker will poll
   SELECT count(*) FROM shipments WHERE COALESCE(last_status, status) IN ('SHIPPED','OUT_FOR_DELIVERY')
     AND COALESCE(tracking_number,'') <> '' AND track_next_poll_at IS NOT NULL;
   ```
3. Enable: set `WORKER_JOBS_ENABLED=true` in `/opt/toko-api/.env` and `sudo systemctl restart toko-worker` (systemd), or change the value in `worker.yaml` and apply it (k8s). Watch the first `job run` lines.

**While jobs are disabled** abandoned checkouts keep their stock reserved indefinitely (checkout no longer sweeps reservations of payable orders), and shipments are tracked only through courier webhooks. Do not leave jobs disabled for long.

**Pause.** Set `WORKER_JOBS_ENABLED=false` and restart the worker. The webhook delivery worker keeps running.

**Tuning.** `JOB_CHECKOUT_EXPIRY_INTERVAL_SEC` (60), `JOB_CHECKOUT_EXPIRY_GRACE_SEC` (600; how long an order stays payable after its deadline), `JOB_CHECKOUT_EXPIRY_SILENT_AFTER_HOURS` (24; older orders expire without notifications, 0 = never silent; orders with a payment proof always notify), `JOB_CHECKOUT_PROOF_HOLD_HOURS` (72), `JOB_BATCH_SIZE` (100), `JOB_LOCK_TTL_SEC` (300; each run is cancelled after 90 % of it so the lock never expires under a running job), `JOB_SHIPMENT_TRACKING_INTERVAL_SEC` (300), `JOB_SEARCH_ALERTS_INTERVAL_SEC` (900; saved-search alerts and deletion of old search activity), `JOB_LOW_STOCK_INTERVAL_SEC` (300), `JOB_CART_REMINDERS_INTERVAL_SEC` (600), `JOB_LOYALTY_INTERVAL_SEC` (300), `JOB_RECOMMENDATIONS_INTERVAL_SEC` (3600), `JOB_HOUSEKEEPING_INTERVAL_SEC` (3600; deletion of expired sessions and mailed tokens, of newsletter addresses a week after their unused link expired, of product views after 30 days (guests) and 180 days (customers), and of audit logs older than `AUDIT_LOG_RETENTION_DAYS`), `SHIPMENT_TRACK_MAX_CALLS_PER_TICK` (50), `SHIPMENT_TRACK_BACKOFF_BASE_SEC` (900), `SHIPMENT_TRACK_BACKOFF_MAX_SEC` (21600), `SHIPMENT_TRACK_MAX_ATTEMPTS` (200), `SHIPMENT_TRACK_MAX_AGE_DAYS` (30), `SHIPMENT_TRACK_SILENT_AFTER_HOURS` (48). Carrier calls go through the `shipping-track` circuit breaker (`CB_SHIPPING_*`). A carrier answer with no data for a waybill (not scanned yet, unknown waybill) counts as `no_tracking_data`, backs off that shipment, and does not count as a breaker failure.

**Tracking state.** `shipments.track_next_poll_at IS NULL` means polling stopped; `track_last_error` says why (`stopped: delivered`, `stopped: returned`, `stopped: lost`, `stopped: max_attempts`, `stopped: max_age`) or holds the last carrier error. To re-poll a shipment: `UPDATE shipments SET track_next_poll_at = now(), track_attempts = 0, track_last_error = NULL WHERE id = '<id>' AND tenant_id = '<tenant>';`.

**Recommendations.** `recommendation_pairs` counts every store again in batches of 500 products, each in its own short transaction, and writes only what changed. `batches_deferred` counts batches that met a product being deleted; the next run repeats them. `surplus_views_deleted` means that a store got more than 500,000 guest views in 30 days: look for one address in the access log. A store with 230,000 orders and 860,000 views took 25 seconds. A run that needs more than 90 % of `JOB_LOCK_TTL_SEC` is cancelled and reports an error; the next one starts with other stores. Metrics: `recommendations_served_total` by `list` and `reason` (`none` counts empty lists), `product_views_total` by `viewer` and `result` (`stored`, `no_consent`, `no_visitor`, `unknown_product`).

**Experiments.** They need no job. `experiment_exposures_total` by `result` counts what the storefront sends: `recorded`, `repeated`, `wrong_variant` (`409`; many of them mean that the storefront keeps the answer of `GET /features` after a sign-in) and `not_running` (`404`). After `JWT_SECRET` is rotated everybody keeps their variant, but a visitor who comes back is counted a second time.

**Reservation anomaly.** A `reservation_anomaly` warning / `reservations_anomalous` counter means expired `RESERVED` reservations exist on orders that are `PAID` or later. They are left untouched; investigate the order's settlement (`payment_events`, webhook logs).

## Loyalty points
The worker job `loyalty` compares delivered orders and settled refunds with `loyalty_order_points` and writes what is missing. It never has to be run by hand or repeated: after a crash or a pause the next run does the rest. The rules are in [the loyalty contract](../contracts/loyalty.md).

- **Counters** of the `job run` line: `orders_credited`, `customers_settled` (points taken back), `referrals_rewarded`, `referrals_rejected`. Metrics: `toko_loyalty_points_total` by `type` (`earned`, `bonus`, `adjusted`) and `toko_loyalty_referrals_total` by `outcome`.
- **Which stores.** Only the tenant ids in `LOYALTY_PROGRAM_STORES` (API and worker; empty: the default store) can run a program. A store that is taken off the list gives no more points, but refunds still take points back.
- **The switch.** `LOYALTY_PROGRAM_ENABLED` belongs to the API and the worker. While it is off nothing is given or taken back. Switched on again, the job catches up with all orders since the store enabled its program. To leave out the orders of a long pause, let the store switch its program off and on with `PUT /admin/loyalty/program` before the worker starts: that moves the start to now.
- **`status` or `updated_at` changed by hand.** An order without points earns when it is `DELIVERED` and its `updated_at` is after the start of the program. A script that touches `orders.updated_at` of old delivered orders gives points to all of them: keep the column as it is, or stop the job (`WORKER_JOBS_ENABLED=false`) and add rows with `earned = 0` for these orders first.
- **A customer asks for points.** `reversed` above what the ledger took back means that spent points are still owed:
  ```sql
  SELECT o.order_number, o.status, o.updated_at, p.earned, p.reversed,
         (SELECT -sum(t.points) FROM loyalty_transactions t WHERE t.reference_id = o.id AND t.type = 'adjusted') AS taken_back
  FROM orders o LEFT JOIN loyalty_order_points p ON p.order_id = o.id
  WHERE o.tenant_id = '<tenant>' AND o.user_id = '<user>' ORDER BY o.created_at DESC LIMIT 20;
  ```
- **A customer asks for a referral reward.** Do not pass the reason on: it can say something about the other customer.
  ```sql
  SELECT status, reason, created_at, settled_at FROM referrals
  WHERE tenant_id = '<tenant>' AND referrer_id = '<user>' ORDER BY created_at DESC;
  ```
- **Balances that differ from their ledger.** `docs/ops/reports/loyalty_per_tenant_impact.sql`, part 4. The program keeps both equal, so a difference comes from data that existed before it or from a change by hand.

## Checkout attempts

`POST /checkout` stores its `Idempotency-Key` on the order (`orders.idempotency_key`), so a repeated request returns the same order.

- `toko_checkout_without_idempotency_key_total` counts checkouts without a key. When it stays flat for a week, switch on `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY` (OP-06 in `docs/OPERATOR_TODO.md`).
- `toko_checkout_replayed_total` counts repeated attempts. A sudden rise means that clients time out before checkout answers: check checkout latency and the payment provider.
- Order numbers come from `order_number_counters`, one row per UTC day. Numbers may have gaps.

## Migrations 000071-000099 (vouchers to order indexes)

All of them only add to the schema and are compatible with the previous binaries.

| File | Change | Lock |
|---|---|---|
| 000071 | `voucher_usages.status` and `released_at`, with a `NOT VALID` check | ACCESS EXCLUSIVE on `voucher_usages`, milliseconds |
| 000073 | two nullable columns on `orders`, new table `order_number_counters` | ACCESS EXCLUSIVE on `orders`, milliseconds |
| 000075 | `NOT VALID` check on `loyalty_profiles.points` (validate with OP-07), two nullable columns on `loyalty_transactions` | ACCESS EXCLUSIVE on both, milliseconds |
| 000077 | nullable `weight_gram` with a `NOT VALID` check on `products` and `product_variants` | ACCESS EXCLUSIVE on both, milliseconds |
| 000078 | `reviews.helpful_count` with a constant default, new table `review_votes` | ACCESS EXCLUSIVE on `reviews`, milliseconds |
| 000081 | tables for saved searches and search activity, `products.first_published_at` with a trigger | ACCESS EXCLUSIVE on `products`, milliseconds |
| 000082 | nullable `sessions.last_used_at`, new tables `session_used_tokens`, `user_two_factor`, `user_recovery_codes` | ACCESS EXCLUSIVE on `sessions`, milliseconds |
| 000083 | user columns of `returns`, `payment_proofs` and `support_messages` become nullable, new table `privacy_preference_changes` | ACCESS EXCLUSIVE on the three tables, milliseconds |
| 000085 | columns with constant defaults and a trigger on `product_images`, new tables `review_photos` and `media_deletions` | ACCESS EXCLUSIVE on `product_images`, milliseconds |
| 000086 | nullable `products.search_version`, new search text trigger on `products`, triggers on `brands` and `categories` | ACCESS EXCLUSIVE on the three tables, milliseconds |
| 000087 | `users.locale` and columns of `newsletter_subscribers` with constant defaults, `NOT VALID` checks | ACCESS EXCLUSIVE on both tables, milliseconds |
| 000088 | new table `low_stock_alerts` | none on existing data |
| 000089, 000092 | nullable or constant-default columns on `support_tickets`, `user_privacy_preferences` and `carts`, new table `marketing_messages` | ACCESS EXCLUSIVE on the three tables, milliseconds |
| 000090, 000091, 000094, 000095 | new tables for recommendations, experiments, loyalty programs and bundles | none on existing data |
| 000072, 000074, 000076, 000079, 000080, 000084, 000093, 000096-000099 | indexes on `voucher_usages`, `orders`, `loyalty_transactions`, `payments`, `refunds`, `domain_events`, `carts`, `shipments` and `payment_events` | built `CONCURRENTLY`; writes continue |

After 000086 the worker writes the search text of all products once, 500 at a time, together with the popularity refresh (`PRODUCT_SALES_REFRESH_SEC`; not when that is `0`). Until then the search finds older products by title and description only. Progress: `SELECT count(*) FROM products WHERE search_version IS NULL`.

`lock_timeout` is 5 seconds. On a timeout nothing changes and the version is dirty: run `migrate force <previous version>`, then deploy again. An interrupted index build leaves an INVALID index: the comment in the file has the exact commands.

## Two-factor sign-in
Staff who lost their phone sign in with a recovery code and set it up again. Without a recovery code, an operator switches it off after checking who is asking, on a channel other than email:
```sql
DELETE FROM user_two_factor WHERE user_id = (SELECT id FROM users WHERE email = '<address>') RETURNING user_id;
```
The next sign-in needs only the password. Ask the person to set it up again.
- `TWO_FACTOR_ENCRYPTION_KEY` lost or changed: the log says `open two-factor secret` and every code fails. Put the old key back. If it is gone, delete the rows as above for each account; recovery codes depend on the same key.
- Alert or many log lines `an exchanged refresh token was used again; session ended` (`toko_auth_refresh_token_reuse_total`): a copied refresh cookie, or a client that keeps an old one. One user: ask them to change the password, which ends every session. Many users right after a storefront release: look at that release first.

## Late payments
A `PAID` provider callback for an order that is already `EXPIRED` or `CANCELLED` records the payment as `PAID` but leaves the order and its (released) stock alone. Midtrans Snap intents now carry an explicit expiry equal to `PAYMENT_INTENT_EXPIRES_MIN`, and older intents without it are kept payable for Midtrans' 24 h default (see "Old Midtrans intents"), so this should be rare: callbacks delayed past the grace period, payments on `CANCELLED` orders, or a Midtrans default window other than 24 h for some method.
- A second payment for an order that another payment already settled is handled the same way (`order_status` in the log and event is then `PAID` or later). It gets an extra `payment_events` row with `event: "webhook.duplicate_capture"`.
- Detection: alert `PaymentRefundNeeded` (`toko_payment_refund_needed_total{provider,reason="order_not_payable"}`); metric `toko_payment_late_total{provider}`; warn log `payment.late: payment captured for an order that is no longer payable; refund required` with `order_id`, `payment_id`, `tenant_id`; domain events `SELECT * FROM domain_events WHERE topic = 'payment.late' ORDER BY occurred_at DESC;`; or `GET /api/v1/admin/payments/refund-needed` (admin UI: Refunds) per tenant. In the admin UI the order shows `paymentStatus: PAID` on an `EXPIRED`/`CANCELLED` order.
- The customer is **not** notified automatically (`payment.late` is ops-only). Contact them.
- Refund the listed `amount` in the provider dashboard (Midtrans/Xendit), then record it with `POST /api/v1/admin/payments/{id}/mark-refunded`. It does not call the provider. `409 NOT_REFUNDABLE` for a payment that is still listed means that a return refund of the same payment is in progress: finish that one first (`GET /api/v1/admin/returns`).

## Cancelled paid orders
Cancelling a `PAID` order (`PATCH /api/v1/admin/orders/{id}/status` with `CANCELLED`) returns its stock and flash-sale quota in the same transaction and never calls the payment provider. The captured payment stays `PAID` until staff have refunded it.
- Detection: alert `PaymentRefundNeeded` with `reason="order_cancelled"`, and the refund-needed list.
- Refund and record it exactly as for a late payment (above).

## Payment amount mismatch
Alert `PaymentAmountMismatch` (`toko_payment_amount_mismatch_total{provider}`): a `PAID` callback with a valid signature was refused with `400 AMOUNT_MISMATCH`, because its amount is missing or is not the amount the payment was created with. Nothing was changed: the order is still unpaid here and expires as usual. The counter increases on every delivery, and providers retry a refused callback, so one payment can count several times.
- Find it: warn log `payment.amount_mismatch: PAID callback refused` with `order_id`, `payment_id`, `tenant_id`, `provider`, `expected_amount` and `callback_amount` (`0` = missing or not whole rupiah).
- Look the transaction up in the provider dashboard and compare the amount received with `expected_amount`.
  - The full amount was received: settle the order with `POST /api/v1/admin/orders/{id}/confirm-payment` (`note`: the provider's transaction id) while it is `PENDING_PAYMENT`. If it has already expired, refund the customer in the dashboard.
  - A different amount was received: refund it in the dashboard and ask the customer to pay again.
  - No money was received: do not confirm the order. Check who sent the callback (request logs of `POST /api/v1/webhooks/payment/{provider}`) and rotate the provider's callback token or server key.
- Many orders at once: the provider changed its callback format, or the account adds fees to the amount. Check the provider's changelog and account settings.

## Manual bank transfer orders
Customers paying by manual transfer upload a proof (`POST /api/v1/payments/{orderId}/proof`). An order with a proof is not expired for `JOB_CHECKOUT_PROOF_HOLD_HOURS` (default 72 h) counted from the **first** proof; re-uploading does not extend the hold. Stock stays reserved meanwhile.
- Confirm a verified transfer with `POST /api/v1/admin/orders/{id}/confirm-payment` (optional `{"note": "..."}`). It settles the order like a provider `PAID` callback (order `PAID`, stock and flash-sale quota committed, voucher settled, `order.paid` email/notification) and is audit-logged. It answers `409 INVALID_STATE` when the latest payment was refunded or a payment of the order was partially refunded. `PATCH .../status` cannot set `PAID`.
- Reject a bogus proof by cancelling: `PATCH /api/v1/admin/orders/{id}/status` with `{"status":"CANCELLED"}`. Its stock and flash-sale quota are released in the same transaction.
- If nobody confirms within the hold, the order expires with the normal `payment.expired` / `order.canceled` notifications (never silently, however old the order is). Because the customer very likely sent money, the job also logs the warning `payment.proof_unreviewed: order expired with an unconfirmed transfer proof; review the transfer and refund if received` (with `order_id`, `tenant_id`, `proof_count`, `first_proof_at`), counts `orders_expired_proof_unreviewed`, and emits the ops-only domain event `payment.proof_unreviewed` (no customer email or in-app notification). Check the bank statement for each one; refund received transfers by hand and contact the customer:
  ```sql
  SELECT aggregate_id AS order_id, payload->>'orderNumber' AS order_number, payload->>'firstProofAt' AS first_proof_at, occurred_at
  FROM domain_events WHERE topic = 'payment.proof_unreviewed' ORDER BY occurred_at DESC;
  ```
- Proof uploads for non-pending orders return `409 INVALID_STATE`.

## Migrations 000049/000050 lock timeout (search & popularity)
Both files start with `SET LOCAL lock_timeout = '5s'` and run as one implicit transaction each (golang-migrate sends each file as a single multi-statement query), so every lock a file takes is held until that file commits. `lock_timeout` only limits how long a statement waits to *acquire* a lock, not how long it is held. Failure mode and recovery on a lock timeout are the same as for 000040.
- `000049_products_search_trgm_simple`: DDL only, no work proportional to the number of products. It runs `CREATE EXTENSION IF NOT EXISTS pg_trgm` (a trusted extension, so the database owner can create it without superuser), adds the nullable column `products.search_vector_simple` (metadata-only, no table rewrite), sets it and the legacy `search_vector` to `STORAGE MAIN` (metadata-only), creates the function `products_search_vector_simple_refresh()` and the row trigger `trg_products_search_vector_simple` (`BEFORE INSERT OR UPDATE OF title, description`).
  - Lock footprint: `ADD COLUMN`/`SET STORAGE` take ACCESS EXCLUSIVE on `products`, which **blocks product reads as well as writes** until the file commits, and `CREATE TRIGGER` takes SHARE ROW EXCLUSIVE. Because the file contains no `UPDATE` and no `CREATE INDEX`, that window is milliseconds (measured ~4 ms for the whole file on 20k products), plus however long it waits to acquire the lock (at most 5 s, then it fails cleanly).
  - Each `products` DDL statement is guarded by a catalog check (`pg_attribute.attstorage`, `pg_trigger`), so when the column, storage setting and trigger already exist the file takes **no lock on `products` at all**.
- `000050_products_search_index_product_sales`: backfills `search_vector_simple` for rows written before the trigger existed (one `UPDATE ... WHERE search_vector_simple IS NULL`), builds the GIN indexes `idx_products_search_simple` (on the column) and `idx_products_title_trgm`, then creates the `product_sales` table.
  - Lock footprint: never ACCESS EXCLUSIVE on `products`. Before the backfill the file takes EXCLUSIVE on `products` (`LOCK TABLE products IN EXCLUSIVE MODE`), so a product write or row lock either finishes before the migration starts its backfill or waits for it. Without that lock a write waiting on an already-backfilled row and the later `CREATE INDEX` deadlock; with only SHARE (the lock the index builds need), a catalog writer that already holds a product row lock (`FOR NO KEY UPDATE` from `AdminGetProductsByIDsForUpdate`, then `UPDATE products` in bulk edit/import) makes the backfill wait on its row while its own `UPDATE` waits on the SHARE lock. Either way golang-migrate stops dirty at 50 and the write may fail with a 500 (`TestIntegrationSearchMigration000050ConcurrentCatalogWriter` reproduces the SHARE deadlock). If any open transaction that has written a product, row-locked one, or inserted a row referencing `products` (an admin edit, but also a checkout reservation or add-to-cart left open) is still running more than 5 s after the file starts, the file fails with `lock timeout` instead (recover as below). The backfill takes ROW EXCLUSIVE and row-locks every row it fills, the index builds take SHARE, and the `product_sales` FK takes SHARE ROW EXCLUSIVE, all until commit. **Plain reads (storefront list, detail, cart and checkout totals) continue. Product writes and row locks (stock flag updates, admin catalog edits, bulk edit/import) wait until the file commits, and so does every INSERT into a table that references `products`, because `EXCLUSIVE` conflicts with the `ROW SHARE` lock the foreign-key check (`SELECT ... FOR KEY SHARE`) takes on the product: checkout inventory reservations, add-to-cart (`cart_items`), favorites and reviews, product alert subscriptions, product questions, `user_product_views` and `order_product_pairs`, and campaign items.** Those requests queue for the whole window (about 1-5 s at 20k products) and time out if it runs longer. Measured on 20k products with ~600-character descriptions: about 5 s on a loaded host, about 1.2 s on an idle one; the cost grows linearly with the catalog.
  - The backfill and index builds are skipped when a valid index of that name already exists. An INVALID index (left by a failed `CREATE INDEX CONCURRENTLY`) makes the file fail with `products search index is INVALID ...`: run `DROP INDEX CONCURRENTLY <name>;`, rebuild it as in step (3) below, `./bin/migrate.new force 49`, then re-run the deploy.
  - After the default path, the backfill has left one dead tuple per product. Run `VACUUM ANALYZE products;` once the deploy is done (autovacuum gets there eventually, but list/count/facet scans read the bloated table until it does).
- Large catalog (**mandatory above ~20k products**, i.e. when pausing product writes for more than ~5 s is not acceptable; optional below): make 000050's backfill and index builds a no-op by doing them by hand, with no long lock, before the deploy. (1) By hand, run the statements of `migrations/000049_products_search_trgm_simple.up.sql` in one transaction (`BEGIN;` file contents `COMMIT;`; ACCESS EXCLUSIVE for milliseconds). Do not touch `schema_migrations`: the deploy later re-runs 000049, which then finds everything in place and takes no lock. From then on every product write fills the column. (2) Backfill in batches until it reports `UPDATE 0`: `UPDATE products SET search_vector_simple = setweight(to_tsvector('simple', coalesce(title, '')), 'A') || setweight(to_tsvector('simple', coalesce(description, '')), 'B') WHERE id IN (SELECT id FROM products WHERE search_vector_simple IS NULL LIMIT 1000);` Then confirm `SELECT count(*) FROM products WHERE search_vector_simple IS NULL;` returns 0: **000050 skips the backfill once the index exists**, so the index must be built only after this reaches 0. (3) `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_products_search_simple ON products USING GIN (search_vector_simple);` and `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_products_title_trgm ON products USING GIN (title gin_trgm_ops);`, then check both are valid (`SELECT indexrelid::regclass, indisvalid FROM pg_index WHERE indrelid = 'products'::regclass;`). (4) `VACUUM ANALYZE products;`. The deploy's `migrate up` then takes no lock on `products` in 000049 and only the brief `product_sales` FK lock in 000050.
  - Why a stored column and not an expression index: broad terms (`dan`, `untuk`, category words; the `simple` config has no stop words) match most of a catalog, so Postgres scans the table and would rebuild two tsvectors per row for the filter and for `ts_rank`. Measured on the 20k-product tenant (count / list / price facet, ms): term in 100% of products, expression index 407 / 793 / 426, stored column 21 / 42 / 34, base branch (stored english column) 19 / 44 / 33; term in ~67%: 405 / 662 / 401 vs 5 / 27 / 18; term in 10%: 4 / 74 / 5 vs 1.5 / 7 / 3.
  - Why `STORAGE MAIN`: two vectors plus a long description push a row past the ~2 kB TOAST target. A vector left `EXTENDED` is moved out of line and every sequential-scan match then pays a TOAST fetch (about 6x slower on broad terms, for whichever vector was moved). With both on `MAIN` the description is moved out of line first, and both the new binary and old binaries keep inline vectors. A `MAIN` value itself is moved out of line only as a last resort, when the row still exceeds ~8 kB (one page), so catalogs with very long (e.g. HTML) descriptions get wider heap rows than before. Non-search list/count/facet timings were measured only with ~600-character descriptions; re-check them on such a catalog.
- The english `products.search_vector` column and `idx_products_search` are **kept on purpose**: the old binaries query them during the deploy window and after an app-only rollback. A follow-up migration in a later release drops them.
- The trigger keeps `search_vector_simple` correct for writes from old binaries too, so the app can be rolled back and forward freely. Rolling back the migrations: `migrate down` from 50 drops `product_sales` and both new indexes (DROP INDEX takes a brief ACCESS EXCLUSIVE); down from 49 drops the column, trigger and function and resets `search_vector` to `EXTENDED`.
- `product_sales` (created at the end of 000050) has no triggers and no backfill, so the migration never locks `orders` or `order_items`. The worker fills the table on its first popularity refresh after restart.
- Recovery after a lock timeout: `./bin/migrate.new force <previous version>` (the version before the failing file), then re-run the deploy off-peak, as for 000040.

## Popularity refresh job (`product_sales`)
- The worker (`cmd/worker`) recomputes `product_sales` from `order_items JOIN orders` once at startup and then every `PRODUCT_SALES_REFRESH_SEC` seconds (default 300; `0` disables the job). Each tenant is refreshed in its own short transaction, guarded by a transaction-scoped advisory lock (`pg_try_advisory_xact_lock`), so several worker replicas never refresh the same tenant concurrently. A replica that finds the lock taken skips that tenant.
- Paid statuses that count: `PAID`, `PACKED`, `SHIPPED`, `OUT_FOR_DELIVERY`, `DELIVERED`. Cancelled or unpaid orders do not count, and rows for products with no paid sales are deleted.
- The payment webhook never touches `product_sales`. This is deliberate: a counter row updated inside the settlement transaction would serialise every paid webhook for a popular product and could exhaust the API's DB pool (see `internal/payment/webhook_concurrency_integration_test.go`).
- Signal: the worker logs `job=product_sales_refresh` with `tenants`, `skipped`, `upserted`, `deleted` and `duration` on every run, or `popularity refresh failed` at error level. `skipped` counts tenants left for the next run: another replica held the tenant's lock, or a product was deleted while the refresh ran (logged as `product deleted during popularity refresh; tenant deferred to next run`; the upsert takes no row lock on `products`, so the FK check fails with 23503 instead). A tenant that is skipped on every run points to constant product deletes during the refresh.
- Manual repair: `product_sales` is derived data. Wait for the next run or restart the worker; `TRUNCATE product_sales;` followed by a worker restart rebuilds it from scratch. Never edit its rows by hand.

## Search scaling limits (`GET /api/v1/products?q=`)
- `q` is capped at 200 characters (400 above). The trigram fuzzy fallback and suggestions run only for 3-64 characters, because their cost grows with `len(q)` (measured on 20k products: a 2,000-character `q` took 4.7 s for the fuzzy count and the same again for suggestions).
- The fuzzy pass (count, list, facets, suggestions) runs in one read-only transaction with `statement_timeout = 500ms` per statement (`catalog.DefaultFuzzyStatementTimeout`) and a 1 s deadline for the whole pass (`catalog.DefaultFuzzyPassTimeout`), so one request holds a pool connection for at most about 1 s. When either fires (and the client is still connected), the API logs `catalog fuzzy search timed out; returning full-text result` at warn level and returns the empty full-text result; the request does not fail. Frequent occurrences mean the catalog has outgrown the cold path below.
- Suggestions (`meta.suggestions`) run only after both full-text and fuzzy search found nothing. For junk input the trigram index answers in under 1 ms. For a query whose words share trigrams with many titles (for example a 3-word typo of common words) Postgres scans the tenant's titles: about 100-120 ms on a 20k-product tenant, growing linearly. Every zero-result search of 3-64 characters can pay this. If a tenant grows far beyond that, consider a dedicated suggestions table or caching suggestions per normalised `q`.
- Broad full-text terms are served by the stored `search_vector_simple` column (see the 000049 section); at 20k products the worst case measured was ~42 ms for the list query and ~21 ms per count/facet query.

## Migrations 000051/000052 lock timeout
`000051_product_alerts` (alert subscription/outbox tables plus triggers on `products` and `product_variants`) and `000052_order_invoices` (`invoice_counters`, `order_invoices`) both start with `SET LOCAL lock_timeout = '5s'` in up **and** down, and `deploy.yml` runs them while the old api/worker still serve traffic. 000051 takes SHARE ROW EXCLUSIVE on `products` / `product_variants` (`CREATE TRIGGER`, FKs from the new tables) and on `domain_events` / `tenants` (FKs from the empty `product_alert_deliveries`). 000052 takes it on `orders` and `tenants` for the FK from the empty `order_invoices`. A long settlement transaction can make either one time out. Neither migration alters `orders` columns or builds an index on a populated table.
- Symptom: the deploy fails with `up: migration failed: canceling statement due to lock timeout`, and later `up` reports `Dirty database version 51` (or `52`). The old binaries keep serving. Nothing is left behind, because each file runs as one implicit transaction with no `CONCURRENTLY` and so no INVALID index.
- Recovery: `./bin/migrate.new force 50` when 51 failed, or `./bin/migrate.new force 51` when 52 failed, then re-run the deploy off-peak. The same `migrate.new` vs `migrate` caveat as 000040 applies.
- Rollback: `down` for 000052 drops `order_invoices` / `invoice_counters` (issued invoice numbers are lost). `down` for 000051 drops the triggers, functions and alert tables (pending subscriptions are lost). Run them only after rolling back the code that queries those tables. Old binaries never reference them, so leaving the schema in place is safe.

## Product alerts drainer
Back-in-stock / price-drop alerts are handled by two goroutines inside each API process, both `alerts.Runner` instances: the **drainer** (`alerts.Dispatcher`) and the **mailer** (`alerts.Mailer`). The drainer runs every 15s, and right away after admin stock/price edits, order cancels and subscribes that race a restock. Several replicas are safe: events and subscriptions are claimed with `FOR UPDATE SKIP LOCKED` and the `notified_at IS NULL` guard, and email rows are leased.
- Drainer: one pass claims up to 200 subscriptions, split evenly across the (up to 100) pending events in the batch. Inside one transaction it writes `notified_at`, the in-app notification, the `domain_events` row (`topic LIKE 'alert.%'`) and a `product_alert_deliveries` row. It never waits on SMTP. An event with more claimable subscriptions than its share stays pending with `last_attempt_at` set, which moves it behind events not yet attempted (`ORDER BY last_attempt_at NULLS FIRST, id`).
- Backlog: `SELECT count(*), min(created_at), count(last_attempt_at) AS rotating FROM product_alert_events WHERE processed_at IS NULL;`. A growing backlog with no `rotating` rows means the drainer is failing; look for `drain product alerts` errors.
- Mailer: leases up to 20 due rows from `product_alert_deliveries`, sends at most 4 at a time through the existing email notifier, and marks each delivered or schedules a retry (backoff 1m, 2m, 4m ... capped at 1h; gives up after 6 attempts and sets `failed_at`). The per-send bound is `2 x SMTP_TIMEOUT_SEC + 5s` because `SMTPSender` applies its timeout to the dial and to the conversation separately; the lease covers a whole pass, so a crash leaves rows that become due again once the lease expires. Delivery is at-least-once.
- Email backlog: `SELECT count(*) FILTER (WHERE delivered_at IS NULL AND failed_at IS NULL) AS pending, count(*) FILTER (WHERE failed_at IS NOT NULL) AS abandoned, max(attempts) FROM product_alert_deliveries;`. Errors are logged as `deliver product alert email`; `last_error` holds the latest one. To resend abandoned rows after fixing the relay: `UPDATE product_alert_deliveries SET failed_at = NULL, attempts = 0, next_attempt_at = now() WHERE failed_at IS NOT NULL;`.
- Retention: processed `product_alert_events` and delivered/abandoned `product_alert_deliveries` older than 7 days are deleted in batches of 1000, at most once an hour per process. `domain_events` rows are not pruned by this feature.
- To stop email for alerts only, set `NOTIFY_EMAIL_TOPIC_ALERT_BACK_IN_STOCK=false` / `NOTIFY_EMAIL_TOPIC_ALERT_PRICE_DROP=false` (deliveries are then marked delivered without sending). In-app notifications are unaffected.

## Migrations 000053/000054 lock timeout (products)
Migrations `000053_product_status` and `000054_product_low_stock_threshold` each run one `ALTER TABLE products ADD COLUMN ... DEFAULT ... CHECK (...)` under `SET LOCAL lock_timeout = '5s'`. The constant default is metadata-only, but the statement needs an `ACCESS EXCLUSIVE` lock on `products` and verifies the inline CHECK in the same statement. `deploy.yml` runs them while the old api/worker still serve storefront traffic, so a long reader on `products` (a slow report, an open transaction) can make them time out.
- Symptom: the deploy job fails with `up: migration failed: canceling statement due to lock timeout`; any later `up` reports `Dirty database version 53. Fix and force version.` (or `54`). The restart steps do not run, so the old binaries keep serving. No column is left behind (each file runs in one implicit transaction).
- Recovery on the host: when 53 failed, `./bin/migrate.new force 52`; when 54 failed, `./bin/migrate.new force 53`. Then re-run the deploy workflow off-peak. If you run `./bin/migrate.new up` by hand instead, finish the remaining deploy steps too: `mv bin/api.new bin/api && mv bin/worker.new bin/worker && mv bin/migrate.new bin/migrate`, then `sudo systemctl restart toko-api toko-worker`.
- Do **not** use `./bin/migrate up`: after a failed deploy `bin/migrate` is the old binary, which does not embed these migrations, and `up` is a silent no-op.
- Rollback order: the new api/worker binaries select `products.status` and `products.low_stock_threshold` in every catalog query. To roll back, **first** restore the previous release binaries and restart `toko-api toko-worker`, **then** run `./bin/migrate down` twice (54, then 53). Running `down` while the new binaries serve makes every catalog request fail. `down` discards draft/archived state (every product becomes visible again on the next `up`, as `published`) and all per-product low-stock thresholds.

## Migration 000055/000056 lock timeout
Migration `000055_tenant_membership_staff_roles` first takes `LOCK TABLE tenant_memberships IN ACCESS EXCLUSIVE MODE`, then backfills `ADMIN` for global admins (`ADMIN` is allowed by the old CHECK) and replaces the `tenant_memberships` role CHECK (added `NOT VALID`, so no validation scan runs under the lock), all under `SET LOCAL lock_timeout = '5s'` in one implicit transaction. `deploy.yml` runs it while the old api still reads `tenant_memberships` on every authenticated request, so a long transaction touching that table makes the `LOCK TABLE` time out (after 5 s, cleanly) instead of queueing requests behind it.
- Why ACCESS EXCLUSIVE up front: the CHECK swap needs ACCESS EXCLUSIVE anyway and it is held until commit whatever the order. Taking it before the backfill means the file never upgrades a lock after row-locking rows. Before this fix the backfill `UPDATE` held ROW EXCLUSIVE and row locks while the `ALTER TABLE` waited to upgrade, so any session that had read the table and then wrote (or `SELECT ... FOR UPDATE`d, as staff changes do) a backfilled row deadlocked with it: `up: migration failed: deadlock detected`, dirty at 55. Locking the table up front in a mode weaker than ACCESS EXCLUSIVE (000050 takes EXCLUSIVE before its backfill) is not enough here, because the later `ALTER TABLE` upgrade still waits on readers. `TestIntegrationRBACMigration000055ConcurrentStaffChange` reproduces the deadlock with the old file and with SHARE ROW EXCLUSIVE.
- Cost: `tenant_memberships` reads (every authenticated request) and writes wait while the file runs. The backfill touches only memberships of users whose `users.roles` contains `admin` (one join over `users`), so the window is milliseconds on typical installs. The down file takes the same lock first.
- `000056_tenant_membership_role_check_validate` then runs `VALIDATE CONSTRAINT`, which takes only SHARE UPDATE EXCLUSIVE and does not block the API.
- Symptom: the deploy job fails with `up: migration failed: canceling statement due to lock timeout`; any later `up` reports `Dirty database version 55` (or `56` if the `VALIDATE` step failed). The restart steps do not run, so the old binaries keep serving. Nothing is left half-applied: each file runs in one implicit transaction.
- Recovery on the host: for a dirty `55`, `./bin/migrate.new force 54`; for a dirty `56`, force `55`. Then re-run the deploy workflow off-peak. If you run `./bin/migrate.new up` by hand instead, finish the remaining deploy steps as described for 000040.
- `000056` can be retried at any time without impact on traffic.
- Do **not** use `./bin/migrate up`: after a failed deploy `bin/migrate` is the old binary and `up` is a silent no-op (same as 000040).
- Rolling back: `000056` down is a no-op (a validated CHECK cannot be un-validated). `000055` down maps the new staff roles and the backfilled `ADMIN` rows to `CUSTOMER` and restores the three-value CHECK as `NOT VALID`, so afterwards `pg_constraint.convalidated` is `false` for `tenant_memberships_role_check` even though every row satisfies it and new writes are checked. To restore the exact pre-migration state, run `ALTER TABLE tenant_memberships VALIDATE CONSTRAINT tenant_memberships_role_check;` (SHARE UPDATE EXCLUSIVE only, safe under traffic).

## Migrations 000057-000070 (per-tenant catalog and voucher uniqueness)
Product slugs, category slugs, brand names and slugs, variant SKUs and voucher codes become unique per tenant. Each global constraint (`products_slug_key`, `categories_slug_key`, `brands_name_key`, `brands_slug_key`, `product_variants_sku_key`, `vouchers_code_key`) is dropped only after its `(tenant_id, ...)` replacement exists and is valid, so uniqueness is enforced at every point of the rollout. `deploy.yml` runs all fourteen files while the old binaries serve traffic.

| File | What | Locks |
|---|---|---|
| 000057 | `product_variants.tenant_id` (nullable), triggers `trg_product_variants_tenant_id_insert` / `trg_product_variants_tenant_id_update` (derive it from the product on insert, on product/tenant change and on any update of a row still NULL; the update trigger's `WHEN` clause keeps ordinary stock/price updates out of plpgsql), FK and `CHECK (tenant_id IS NOT NULL)` both `NOT VALID` | ACCESS EXCLUSIVE on `product_variants`, SHARE ROW EXCLUSIVE on `tenants`; metadata-only, milliseconds |
| 000058 | backfill `tenant_id` from `products`; first a guard (a bounded exact count, `ACCESS SHARE` only) refuses to run above 50k variants while rows are still NULL (see large catalogs below) | EXCLUSIVE on `product_variants` for the whole file: plain reads continue; variant writes and row locks (checkout reservations, stock/price edits, bulk/import) wait, and so do inserts into tables that reference `product_variants` (`cart_items.variant_id` add-to-cart, variant alert subscriptions); the 5 s `lock_timeout` also covers any open transaction that has inserted such a row |
| 000059 | `VALIDATE` the CHECK and the FK | SHARE UPDATE EXCLUSIVE: no impact on reads or writes |
| 000060, 000062, 000064, 000066, 000067, 000069 | `CREATE UNIQUE INDEX CONCURRENTLY` `uq_product_variants_tenant_sku`, `uq_products_tenant_slug`, `uq_categories_tenant_slug`, `uq_brands_tenant_name`, `uq_brands_tenant_slug`, `uq_vouchers_tenant_code` (single-statement files, no `lock_timeout`) | never block reads or writes; each waits for transactions already open when it starts |
| 000061 | verify `uq_product_variants_tenant_sku` is valid, `SET NOT NULL` (no scan, thanks to the validated CHECK), drop the CHECK and `product_variants_sku_key` | ACCESS EXCLUSIVE on `product_variants`, milliseconds |
| 000063, 000065, 000068, 000070 | verify the replacement index(es) are valid, then drop the global constraint(s) of `products`, `categories`, `brands`, `vouchers` | ACCESS EXCLUSIVE on that one table, milliseconds |

- The 000058 backfill is the only row-proportional step under a lock. It takes EXCLUSIVE before it row-locks anything: a weaker mode lets a catalog writer that already holds a variant row lock (FOR NO KEY UPDATE, ROW SHARE) wait on a backfilled row while the backfill waits on the writer's row, which deadlocks and leaves the migration dirty (`TestIntegrationVariantsBackfill000058ConcurrentCatalogWriter` reproduces that with SHARE ROW EXCLUSIVE). Measured on a loaded 8-core dev host: about 10 s for 200k variants (50k products), about 4 s of which is the row writes themselves; the cost grows linearly. **Checkout, add-to-cart and stock edits pause for that long (inserts into `cart_items` and variant alert subscriptions wait on the foreign-key check, as do reservations and stock edits).**
- Large catalogs (more than ~50k variants, or whenever pausing variant writes for more than a few seconds is not acceptable): 000058 refuses to run when `product_variants` holds more than 50000 rows (a bounded exact count, `SELECT count(*) FROM (SELECT 1 FROM product_variants LIMIT 50001) s`, so it also works on a never-analyzed table where `pg_class.reltuples` is -1) and any variant still has a NULL `tenant_id` (`product_variants has more than 50000 rows and tenant_id is not backfilled ...`). It checks before taking its EXCLUSIVE lock (the probes take only `ACCESS SHARE`, which blocks nothing), so no write is held up, but golang-migrate stops dirty at 58 (57 is applied): run the procedure below, then `./bin/migrate.new force 57` and re-run the deploy. Better, run it before the deploy so 000058 is a no-op. (1) Run `migrations/000057_product_variants_tenant_id.up.sql` by hand in one transaction (`BEGIN;` file contents `COMMIT;`; ACCESS EXCLUSIVE for milliseconds). Skip this step if the deploy already applied 000057. Do not touch `schema_migrations`: every statement in 000057 is idempotent and the deploy re-runs it. From then on the trigger fills every inserted or updated variant. (2) Backfill in keyset batches by `id`, each batch committed on its own so row locks last one batch only. Save the block below as `backfill.sql` and run it with `PGOPTIONS='-c statement_timeout=0' psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f backfill.sql` (the whole `DO` block is one statement, so a role-level `statement_timeout` would otherwise cancel the entire backfill; autocommit; not inside `BEGIN`, which would make the `COMMIT` fail). Each batch walks the next 1000 ids of the primary key, so it never rescans rows already done. If a batch hits a deadlock with checkout, the block stops with an error; simply run it again (it only updates rows still NULL). (3) Confirm `SELECT count(*) FROM product_variants WHERE tenant_id IS NULL;` is 0. The deploy's 000058 then passes the guard and holds EXCLUSIVE only for one scan that finds nothing.

```sql
DO $$
DECLARE
  last_id uuid := '00000000-0000-0000-0000-000000000000';
  next_id uuid;
BEGIN
  LOOP
    SELECT id INTO next_id
    FROM (SELECT id FROM product_variants WHERE id > last_id ORDER BY id LIMIT 1000) batch
    ORDER BY id DESC LIMIT 1;
    EXIT WHEN next_id IS NULL;
    UPDATE product_variants v SET tenant_id = p.tenant_id
    FROM products p
    WHERE p.id = v.product_id AND v.id > last_id AND v.id <= next_id AND v.tenant_id IS NULL;
    COMMIT;
    last_id := next_id;
  END LOOP;
END;
$$;
```
- Old binaries during the rollout: the old binaries are `main`'s, and they keep serving from the start of 000057 until `deploy.yml` restarts api/worker. Inserts and updates of variants keep working (the triggers fill `tenant_id`). `main`'s product slug lookup filters by tenant, and its tenant-less `GetBrandBySlug`/`GetCategoryBySlug` queries have no callers. **Voucher codes do not:** `main` resolves them by code alone. The cart's `GetVoucherByCode` (`WHERE code = $1 LIMIT 1`), the voucher service's `Preview`/`Settle` (`GetVoucherByCodeForUpdate`, `WHERE code = $1`), `IncrementVoucherUsageByCode` and the admin `UpdateVoucher` (`WHERE code = $1`) carry no tenant check. Once 000070 has dropped `vouchers_code_key`, two tenants can hold the same code, and until the restart an old binary can apply the other tenant's voucher to a cart (its discount, limits and minimum spend), record a settlement's usage and `used_count` against the other tenant's voucher, or have an admin edit overwrite every voucher with that code. **Window:** from the commit of 000070 until every old api/worker process has been replaced, normally the few seconds between `migrate` and the restart, longer if the restart step fails or is delayed. A shared code can only appear by being created in that window, because before 000070 the global constraint rejects it. **Mitigation:** do not create vouchers (admin UI/API, the seeder, imports) from the start of the deploy until the new binaries are serving, and do not create a code that another tenant already uses until then. If the restart fails after 000070, restart onto the new binaries before you lift the freeze. To check afterwards for codes created in the window: `SELECT code FROM vouchers GROUP BY code HAVING count(DISTINCT tenant_id) > 1;`. The seeder's new `ON CONFLICT (tenant_id, ...)` clauses need the new indexes, so run the new seeder only after the migration.
- Symptom (transactional files 57, 58, 59, 61, 63, 65, 68, 70): `up: migration failed: canceling statement due to lock timeout`, later `Dirty database version N`. Nothing from the failing file is applied (one implicit transaction). Recovery: `./bin/migrate.new force <N-1>`, then re-run the deploy off-peak; same `migrate.new` vs `migrate` caveat as 000040.
- Symptom (CONCURRENTLY files 60, 62, 64, 66, 67, 69): the build fails or is interrupted, `Dirty database version N`, and Postgres may leave an INVALID index (a later `IF NOT EXISTS` would skip it). Recovery: check with `SELECT indisvalid FROM pg_index WHERE indexrelid = '<index>'::regclass;`, then `psql "$DATABASE_URL" -c 'DROP INDEX CONCURRENTLY IF EXISTS <index>;'`, `./bin/migrate.new force <N-1>`, re-run the deploy. If an INVALID index slips through anyway, the following drop migration refuses to run (`per-tenant unique index on <table> is missing or INVALID`) and the global constraint stays in place; fix the index as above and force back to the version before the index file.
- Rolling back: roll the binaries back first (the new binaries rely on the per-tenant indexes, e.g. the seeder's `ON CONFLICT`). **Run the downs with this release's migrate binary**, not `main`'s: `main`'s `bin/migrate` embeds migrations only up to 000039 and cannot run these downs. Before you restore the old binaries, keep a copy of this release's binary (for example `cp bin/migrate bin/migrate.rollback`) and run `./bin/migrate.rollback down` (one migration per run; repeat it N times) and `force` with it. The drop migrations' downs re-add the global constraints with a plain `ADD CONSTRAINT ... UNIQUE`, which builds the index under ACCESS EXCLUSIVE on that table, and **fails with a unique violation once two tenants share a value** (`could not create unique index "<name>_key"`). Nothing is changed, but golang-migrate leaves the version dirty one below the failing file (for example `Dirty database version 69` when the 000070 down fails): clear it with `./bin/migrate.rollback force 70` before anything else. Find the clashes first, for example `SELECT slug, count(*) FROM products GROUP BY slug HAVING count(DISTINCT tenant_id) > 1;` (likewise `categories.slug`, `brands.name`, `brands.slug`, `product_variants.sku`, `vouchers.code`), rename one side, then run the down again. The CONCURRENTLY downs drop the per-tenant indexes only after the global constraint is back. 000059 and 000058 downs are no-ops; 000057 down drops the triggers, function and column. **Once any identifier is shared across tenants, the downs fail and rollback becomes binary-only** until every clash is renamed: the schema stays at 70 with per-tenant uniqueness only, under the old binaries. The voucher caveat above then applies for as long as the old binaries run, not just for seconds: they resolve a shared code to either tenant's voucher. Rename the clashing voucher codes before you roll the binaries back, or keep the old binaries only briefly and roll forward.
