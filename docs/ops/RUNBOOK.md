# Runbook

What to do when something breaks, and what to know to run the API and the worker.

## The host

Production is one host with the services `toko-api` and `toko-worker` (systemd), PostgreSQL 16
and Redis 7.

| What | Where |
|---|---|
| Settings of both services | `/opt/toko-api/.env`; every variable is in `.env.example`. Restart the service after a change. |
| Programs | `/opt/toko-api/bin/{api,worker,migrate}`; the previous release is `*.prev` |
| Logs, one JSON object per line | `journalctl -u toko-api -o cat`, `journalctl -u toko-worker -o cat` |
| Health | `GET /health/ready` and `/health/live` on the API, `/health/live` on the worker's port 8081 |

The commands below use `DATABASE_URL` and `REDIS_URL`. To set them on the host:

```sh
cd /opt/toko-api
export DATABASE_URL=$(sed -n 's/^DATABASE_URL=//p' .env | tail -n 1 | tr -d "\"'")
export REDIS_URL=$(sed -n 's/^REDIS_URL=//p' .env | tail -n 1 | tr -d "\"'")
```

`<tenant>` in a query is the id of the store: `SELECT id, slug FROM tenants;`. Requests to
`/api/v1/admin/queue/...` and `/api/v1/admin/webhook-deliveries` need the access token of a
user with the global role `admin`.

## Alerts

The rules are in `deploy/prometheus/alerts*.yml`, the dashboards in `deploy/grafana/dashboards`.
Each alert has a `runbook_url` that leads to its section here. `critical` means now, `warning`
means today.

Prometheus must scrape the API and the worker with `honor_labels: true`
(`deploy/prometheus/scrape.example.yml`). Without it Prometheus renames the label `job` of the
job metrics: `ProcessMissing` and `PeriodicJobsMissing` then fire all the time, and
`PeriodicJobStalled` does not see a stalled job.

After a change of the rules:

```sh
promtool check rules deploy/prometheus/alerts.yml deploy/prometheus/alerts_jobs.yml deploy/prometheus/alerts_queue_breaker.yml
promtool test rules deploy/prometheus/alerts_test.yml
go test ./deploy
```

## HTTP errors and slow answers

Alerts: `HighErrorRateWarning`, `HighErrorRateCritical`, `HighLatencyP95Warning`,
`HighLatencyP95Critical`.

1. Did a release or a change of `.env` come just before? Roll back first, search later
   ([Release and rollback](#release-and-rollback)).
2. `curl -s http://127.0.0.1:8080/health/ready` shows whether PostgreSQL and Redis answer.
3. Find the route and the cause. An error has the same `request_id` in both lines:
   ```sh
   journalctl -u toko-api --since '15 min ago' -o cat | grep '"level":"error"' | tail -20
   journalctl -u toko-api --since '15 min ago' -o cat | grep '"status":5' | tail -20
   ```
4. Slow, without errors: look at [the database connections](#database-connections-used-up) and
   at the breakers. `POST /checkout` and `POST /payments/intent` include the answer of the
   payment provider. For a slow query see [QUERY_TUNING.md](QUERY_TUNING.md).

**Customers get `429`.** They reached a request limit. One address may send 240 requests per
minute, one user or guest address 120, and all guests together 12000 (`RATE_LIMIT_GLOBAL_MAX`). If all shoppers seem to
share one address, `TRUSTED_PROXIES` is wrong (OP-10 in [OPERATOR_TODO.md](../OPERATOR_TODO.md)).
If the traffic is real, raise the limits (OP-28).

## Too many requests at once

Alerts: `InFlightSaturationWarning`, `InFlightSaturationCritical`. The API serves
`HTTP_MAX_INFLIGHT` (400) requests at once; more have to wait. Of one address only `HTTP_MAX_PER_ADDRESS` (4)
run at once, so if everything is slow at little load, `TRUSTED_PROXIES` may be wrong (OP-10).

- Usually something is slow and requests pile up: go on as for
  [slow answers](#http-errors-and-slow-answers).
- Open event streams count too. `toko_event_streams_open` shows them; they take at most a
  quarter. `ORDER_EVENTS_ENABLED=false` and `SUPPORT_CHAT_ENABLED=false` switch them off.
- Raise the limit only when the database has room for it, and change the two alert rules too.

## Database connections used up

Alerts: `DBPoolSaturationWarning`, `DBPoolSaturationCritical`. The API has `DB_MAX_OPEN_CONNS`
(5) connections and the worker `WORKER_DB_MAX_OPEN_CONNS` (2). Requests wait for a free one.

1. See what holds them:
   ```sql
   SELECT pid, application_name, state, now() - xact_start AS transaction_age, wait_event_type, left(query, 80) AS query
   FROM pg_stat_activity
   WHERE application_name IN ('toko-api', 'toko-worker') AND state <> 'idle'
   ORDER BY xact_start;
   ```
2. One old transaction blocks the others: `SELECT pg_terminate_backend(<pid>);` ends its connection,
   and the program opens a new one.
3. Many short ones: raise `DB_MAX_OPEN_CONNS` and restart the API. All processes together must
   stay below `SHOW max_connections;`.

## Circuit breakers

Alert: `BreakerOpenTooLong`; `RedisUnavailable` and `PaymentCircuitOpen` have their own sections.
A breaker stops calls to a service that fails and lets one through now and then.
`breaker_state` is 0 closed, 1 open, 2 trying again. The log line is `breaker_transition`.

| `target` | Effect while it is open | Look at |
|---|---|---|
| `redis` | [Redis outage](#redis-outage) | |
| `payment-midtrans`, `payment-xendit` | [Payment provider outage](#payment-provider-outage) | |
| `shipping-rates` | Shipping quotes fail unless they are cached, so customers cannot check out | RajaOngkir, `RAJAONGKIR_API_KEY` |
| `shipping-track` | The worker does not poll parcels; it goes on afterwards | RajaOngkir |
| `webhook-delivery` | Outbound webhooks to the endpoint that is down fail and are tried again; the others go on. Every endpoint has a breaker of its own, and the metric is that of the endpoint called last | Failed deliveries by `endpointId`; switch the broken endpoint off with `PUT /api/v1/admin/webhooks/{id}` |
| `media-storage` | Image uploads fail | The bucket and its keys |

An open breaker closes by itself. A state that does not change may also mean that nobody calls
the service. Restarting the process closes it.

## Redis outage
The API and the worker need Redis to **start**: a wrong `REDIS_URL` then fails the deploy instead of running without it. An outage **later** stops neither. Until Redis is back do not restart them, nor the host; a release refuses by itself. If one is `failed` afterwards, restart it. Alerts: `RedisUnavailable`, `RedisCommandErrors`, `LockFailOpen`, `IdempotencyFailOpen`.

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
3. After more than two minutes, compare the provider's dashboard with orders in `PENDING_PAYMENT`. For a payment that is settled there, send its notification again from the dashboard, or confirm it with `POST /api/v1/admin/orders/{id}/confirm-payment` and `{"method": "gateway"}`. Do it before `JOB_CHECKOUT_EXPIRY_GRACE_SEC` (10 minutes after the payment deadline) ends, or set `WORKER_JOBS_ENABLED=false` meanwhile: a payment that arrives for an expired order has to be refunded.
4. If Redis came back empty, see [DISASTER_RECOVERY.md](DISASTER_RECOVERY.md#redis).

## Payment provider outage

Alert: `PaymentCircuitOpen`. `/health/ready` does not check providers.

**Effect.** `POST /checkout` still creates orders, without a payment link.
`POST /payments/intent` fails until the provider answers, and the customer can try again. An
order without a payment expires 25 minutes after it was created (`PAYMENT_INTENT_EXPIRES_MIN`
plus `JOB_CHECKOUT_EXPIRY_GRACE_SEC`). Paid orders are not affected. Refunds that were sent
keep an unknown outcome and are looked up at the provider before they are sent again.

1. Look at the provider's status page and dashboard, and at recent changes of its keys in `.env`.
   A wrong key is a refusal (4xx) and does not open the breaker, but no payment works.
2. It takes long: tell customers in the shop. They can pay by manual transfer when
   `PAYMENT_BANK_NAME`, `PAYMENT_BANK_ACCOUNT_NAME` and `PAYMENT_BANK_ACCOUNT_NUMBER` are set
   ([Manual bank transfer orders](#manual-bank-transfer-orders)).
3. Another provider is under contract: set `PAYMENT_PROVIDER=xendit`, `XENDIT_SECRET_KEY` and
   `XENDIT_CALLBACK_TOKEN` (the API does not start without the token), or `midtrans` and
   `MIDTRANS_SERVER_KEY`, and restart both services. Callbacks of the other provider are still
   accepted, so keep its keys.
4. The breaker lets one request through after `CB_PAYMENT_OPEN_SEC` (30) and closes when it
   succeeds. It opens when at least `CB_PAYMENT_FAILURE_RATE_THRESHOLD` (0.5) of
   `CB_PAYMENT_MIN_REQUESTS` (20) calls end without an answer or with a 5xx.
5. Afterwards place a test order and compare the provider's dashboard with unpaid orders, as in
   step 3 of [Redis outage](#redis-outage).

## Queues and dead letters

Alerts: `HighQueueFailureRate`, `DLQSizeHighWarn`, `DLQSizeHighCrit`, `WebhookP99Slow`,
`WebhookDeliveryGivenUp`. The worker sends mail (`email-delivery`), pushes (`push-delivery`) and
outbound webhooks (`webhook-delivery`) from queues in Redis.

**Mail and pushes.** A task that failed `QUEUE_MAX_ATTEMPTS` (8) times becomes a dead letter in
the table `queue_dlq`. The attempts take about an hour and a half, so a longer outage of the mail
server leaves dead letters.

1. `GET /api/v1/admin/queue/dlq?kind=email-delivery` shows them with a short `lastError`. The full
   error is in the worker's log; search for the `event_id`.
2. Remove the cause. `GET /api/v1/admin/queue/stats?kind=email-delivery` shows how much waits.
   `too many mails to unconfirmed addresses` is the limit `RATE_LIMIT_UNCONFIRMED_MAIL_MAX` (1000 an hour), or for alerts
   `RATE_LIMIT_UNCONFIRMED_ALERT_MAIL_MAX` (300): somebody uses the
   shop to send mail to strangers, or it has more orders than that. This shows who they go to; then raise it:
   `SELECT e.payload->>'email', count(*) FROM queue_dlq d JOIN domain_events e ON d.idem_key = 'email:' || e.id WHERE d.kind = 'email-delivery' GROUP BY 1 ORDER BY 2 DESC LIMIT 20;`
3. Send them again: `POST /api/v1/admin/queue/dlq/replay` with `{"kind": "email-delivery", "limit": 50}`
   or `{"ids": ["..."]}`. A replayed task gets all its attempts again; when they fail it is a
   dead letter again. The text and the recipient are read again from the event, so nobody else gets the mail.
4. The job `housekeeping` deletes dead letters after `QUEUE_DLQ_RETENTION_DAYS` (90). To delete some earlier:
   `DELETE FROM queue_dlq WHERE kind = 'email-delivery' AND created_at < now() - interval '7 days';`

What is not repeated and only logged as a warning: mail to an address the server refuses, pushes
a push service refuses with a 4xx, and pushes to an address the worker may not call. The last
case (`push send failed; not retrying`) means that the DNS of the host answers with a private or
reserved range: fix the DNS, not the subscriptions. A push subscription that answers `404` or
`410` is deleted.

**Webhooks.** A delivery is tried `WEBHOOK_DEFAULT_MAX_ATTEMPTS` (6) times, the last one about
3 minutes after the first, and then has the status `DLQ`.
`GET /api/v1/admin/webhook-deliveries?status=DLQ` lists them with the answer of the receiver.
When the receiver works again: `POST /api/v1/admin/webhook-deliveries/{id}/replay` for each one.

**Nothing is sent at all.** Is the worker running, and are `SMTP_*` (and `PUSH_VAPID_*`) set? The
worker logs `SMTP_HOST not set` at the start.

## Outbox relay

Every change stores its event in `domain_events`. `dispatched_at IS NULL` means that its mails,
pushes, notifications and webhooks were not all queued. The worker dispatches such events again:
older than `OUTBOX_RELAY_MIN_AGE_SEC` (30), younger than `OUTBOX_RELAY_MAX_AGE_SEC` (24 h), every
`OUTBOX_RELAY_INTERVAL_SEC` (15), at most `OUTBOX_RELAY_MAX_ATTEMPTS` (10) times. Repeating is
safe: every step knows the event id.

```sql
SELECT id, topic, occurred_at, dispatch_attempts, last_dispatch_error
FROM domain_events WHERE dispatched_at IS NULL ORDER BY occurred_at DESC LIMIT 50;
```

After the cause is gone, let the relay try again:
`UPDATE domain_events SET dispatch_attempts = 0 WHERE dispatched_at IS NULL AND occurred_at > now() - interval '1 day';`.
Events of product alerts (`alert.%`) have a queue of their own ([Product alerts](#product-alerts)).

## Release and rollback
A push to `main` runs `.github/workflows/deploy.yml`. It uploads the binaries and runs `deploy/release.sh` on the host:

1. `migrate.new up`. **When it fails, nothing else changes**: the running release keeps running. The reason is in `/opt/toko-api/bin/migrate.log` on the host, not in the public workflow log. See [When a migration fails](#when-a-migration-fails).
2. The running binaries are kept as `bin/*.prev`, the new ones are activated and both services restart.
3. `/health/ready` must answer `200` within 60 s, and both services must stay active, without a restart by systemd, for another 15 s.
4. When step 2 or 3 fails and the programs are other ones than before, `bin/*.prev` is put back, the services restart and are checked again. The workflow run fails either way. The rejected binaries stay as `bin/*.failed` until the next successful release; `journalctl -u toko-api -u toko-worker` has the reason.

**Two runs at once.** A run that was cancelled goes on on the host. The next one waits for it for up to 20 minutes. Each
uploads to a directory of its own (`bin/upload.<run>`), so they do not mix.

**Migrations are not rolled back.** By policy a migration only adds to the schema, so the previous release works with the new schema: add columns with a default or nullable, never rename or drop something the previous release uses, and remove it one release later.

**The run says that the previous release is not healthy either (exit code 2).** The cause is usually not the release: check PostgreSQL (`/health/ready` is `503` without it) and Redis (the API does not start without it). Then `systemctl status toko-api toko-worker`: systemd gives a service up that crashed several times in a row, so restart one that is `failed` with `sudo systemctl restart <service>`.

**Roll back by hand**, for example when an error shows up hours later. `bin/*.prev` is the release that ran before the last
one with other programs; a push that changed documents only leaves it alone, and is never rolled back.
```sh
cd /opt/toko-api
for b in api worker migrate; do cmp -s bin/$b bin/$b.prev || echo "$b differs"; done   # no line: there is no older release here
for b in api worker migrate; do cp -p bin/$b.prev bin/$b.tmp && mv bin/$b.tmp bin/$b; done
sudo systemctl restart toko-api toko-worker
curl -fsS --retry 20 --retry-delay 1 --retry-connrefused -o /dev/null -w '%{http_code}\n' "http://127.0.0.1:$(sed -n 's/^PORT=//p' .env | tail -1 | grep . || echo 8080)/health/ready"
```
Until the next release, do not use `./bin/worker forget-account`: an older worker may not know it, and starts as a second
worker instead.

Then bring `main` in line, or the next push releases it again. Keep the migrations, the documents, the deploy script and its workflow:
the schema stays, and an older `migrate` that does not know its version stops the deploy.
```sh
git revert --no-commit -m 1 <merge commit>
git checkout HEAD -- migrations deploy/release.sh .github/workflows/deploy.yml docs   # also after a conflict
go test ./... && git commit && git push
```

After a rollback to the release that ended with migration 000070, links in password reset and confirmation mails of the newer release stop
working: customers ask for a new mail. A payment through the second or a later Midtrans link of an order is refused by the
older release (`400 INVALID_ORDER_ID` in the provider's dashboard): confirm it by hand. When the first link of such an order expires, the older release ends the order; then the payment can only be
returned. The older release cannot refund such a payment at Midtrans either: refund it in the dashboard. Its
`POST /api/v1/admin/payments/{id}/mark-refunded` records that only for an expired or cancelled order; leave a return open
until the newer release is back, which can record it (`{"method": "manual"}`). Order numbers go on in the older, lower range of the day.
It does not put the goods of a cancelled paid order back into stock: staff do that by hand again.
`PRICING_TAX_RATE_BPS=0` is 11 % there: the older release does not accept 0. With `QUANTITY_PRICING_ENABLED=true` it keeps the
price for many pieces when a shopper takes fewer: give the lines their normal price right after the rollback, sales excepted:
`UPDATE cart_items i SET unit_price = v.price, subtotal = v.price * i.qty FROM product_variants v WHERE v.id = i.variant_id AND i.campaign_id IS NULL AND i.unit_price < v.price;`
With `VOUCHER_RESERVE_AT_CHECKOUT=true` switch that off first, and go back only when
`SELECT count(*) FROM voucher_usages WHERE status = 'RESERVED'` is 0: the older release never gives such a use back.

**Settings** (GitHub environment `production`): `DEPLOY_HEALTH_PORT` when the API's port is not `PORT` of `/opt/toko-api/.env` (default 8080); `DEPLOY_KNOWN_HOSTS` with the host's public keys (`ssh-keyscan -p <port> <host>`, compared with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the host). The deploy user needs `sudo systemctl restart` and `is-active` for both services, and `curl` or `wget` on the host.

### When a migration fails

The running release keeps serving. On the host:

1. Read `/opt/toko-api/bin/migrate.log` and `./bin/migrate.new version`. A file that failed is
   `failed half way` there, and every later `up` says `Dirty database version N` until this is resolved.
   While a migration runs, the file it works on is `failed half way`, too: wait until it has ended.
   `migrate.new version` only reads. Do not use `bin/migrate version` of the running release meanwhile: an
   older one waits for the migration, which can end an index that is being built.
2. **`canceling statement due to lock timeout`:** another transaction held a table for more than
   5 seconds, six times in a row with pauses of 10 seconds. A deadlock (`deadlock detected`) is repeated in the same way.
   The schema is not marked as dirty then: go on with step 6. When the log says
   `failed half way and is not repeated`, it is: go on with step 3. A file with several
   transactions (000077, 000095, 000101) may be applied in part; running it again is safe.
3. **An index was being built** (`CREATE INDEX CONCURRENTLY`): an unfinished index may remain,
   and a second run would keep it. Find and drop it, then `./bin/migrate.new force <N-1>`:
   ```sql
   SELECT indexrelid::regclass AS index, indrelid::regclass AS "table" FROM pg_index WHERE NOT indisvalid;
   ```
   ```sh
   psql "$DATABASE_URL" -c 'DROP INDEX CONCURRENTLY IF EXISTS <index>'
   ```
4. **Nothing happens for minutes:** building an index waits for every older transaction, for example a forgotten
   `BEGIN` in `psql`. `SELECT pid, application_name, state, xact_start, query FROM pg_stat_activity WHERE xact_start IS NOT NULL ORDER BY xact_start;`
   shows the oldest. Run it with `sudo -u postgres psql <database>`: the user of the shop does not see the transactions
   of others. End it there, or with `SELECT pg_terminate_backend(<pid>);`. The migration goes on by itself.
5. Another error: read the comment at the top of `migrations/<N>_*.up.sql` first.
6. Run the workflow "Deploy Production" again, at a quiet time. The query of
   [Database connections used up](#database-connections-used-up), without the condition on
   `application_name`, shows who holds a transaction open.

Use `migrate.new`, not `migrate`: after a failed deploy `bin/migrate` is still the one of the
running release and does not know the new files.

## Shutdown
On `SIGTERM` (systemd stop and restart, Kubernetes) both processes finish what they do. A second signal ends them at once.

- **API:** `/health/ready` answers `503` while requests are still served for `API_SHUTDOWN_DRAIN_SEC` (5; 0 in development), then the port closes. Requests in flight get `API_MAX_SHUTDOWN_GRACE_SEC` (30) to finish; what is left is cancelled. Redis and PostgreSQL connections close last.
- **Worker:** it takes no new task. Running tasks get `WORKER_SHUTDOWN_GRACE_SEC` (25) to finish; what is left is cancelled and returned to the queue without counting the attempt. Periodic jobs stop after the current step and log `status=interrupted`; the next run repeats it.
- The process manager must wait longer than that: `TimeoutStopSec` of at least 45 (systemd default: 90), `terminationGracePeriodSeconds: 45` in `deploy/k8s`.

## Periodic jobs (worker)

Alerts: `PeriodicJobStalled`, `PeriodicJobFailing`, `PeriodicJobsMissing`, `PeriodicJobItemErrors`,
`ProcessMissing`. The log line `worker starting` lists every job with its interval.

| Job | Every | What it does |
|---|---|---|
| `checkout_expiry` | 60 s | Expires unpaid orders and gives their stock, sale quota and vouchers back |
| `shipment_tracking` | 5 min | Asks the carrier about parcels |
| `search_alerts` | 15 min | Matches saved searches with new products, deletes old search activity |
| `low_stock` | 5 min | Tells staff about low stock |
| `cart_reminders` | 10 min | Reminds customers of carts; needs `CART_REMINDERS_ENABLED` |
| `loyalty` | 5 min | Gives and takes back points; needs `LOYALTY_PROGRAM_ENABLED` |
| `recommendation_pairs` | 1 h | Counts products bought and looked at together; needs `RECOMMENDATIONS_V2_ENABLED` |
| `refunds` | 1 h | Asks the payment providers about [refunds that are under way](#refunds-that-fail-later) |
| `housekeeping` | 1 h | Deletes data whose period has ended ([DATA_PROTECTION.md](DATA_PROTECTION.md)) |
| `product_sales_refresh` | 5 min | [Popularity](#popularity-refresh-job-product_sales) |
| `outbox_relay` | 15 s | [Outbox relay](#outbox-relay) |
| `product_alerts`, `product_alert_emails` | 15 s | In the API: [Product alerts](#product-alerts) |

The jobs up to `housekeeping` run only with `WORKER_JOBS_ENABLED=true` (default `false`). A job whose feature is
off runs and does nothing. The intervals are `JOB_*_INTERVAL_SEC`, `PRODUCT_SALES_REFRESH_SEC` and
`OUTBOX_RELAY_INTERVAL_SEC`.

**What to do**

- `ProcessMissing`: `systemctl status toko-api toko-worker`. When the process runs, check that
  Prometheus reaches it. The worker serves `/metrics` on `WORKER_METRICS_ADDR` (`127.0.0.1:8081`);
  a port that is taken is logged as `metrics listener not started` and does not stop the worker.
- `PeriodicJobsMissing` alone: `WORKER_JOBS_ENABLED` is not `true`. Do not leave it off for long:
  unpaid orders keep their stock, and parcels are followed only by courier callbacks.
- `PeriodicJobStalled`, `PeriodicJobFailing`: read the runs of the job. Each needs a lock in Redis
  and PostgreSQL:
  ```sh
  journalctl -u toko-worker --since '3 hours ago' -o cat | grep '"job":"<name>"' | tail
  ```
  `status` is `success`, `error` or `interrupted` (the worker was stopped; the next run repeats
  it). A run is cancelled after 90 % of `JOB_LOCK_TTL_SEC` (300); raise it when a job needs longer.
- `PeriodicJobItemErrors`: the run went on without some items. The log names each one.

**Pause.** Set `WORKER_JOBS_ENABLED=false` and restart the worker. Mail and webhooks go on.

**Switch on again after a long pause.** All overdue orders expire in the first runs. Orders whose
deadline passed more than 24 hours ago (`JOB_CHECKOUT_EXPIRY_SILENT_AFTER_HOURS`) expire without a
mail. To see how many there are:

```sql
SELECT o.tenant_id, count(*) FROM orders o
WHERE o.status = 'PENDING_PAYMENT'
  AND COALESCE((SELECT max(p.expires_at) FROM payments p WHERE p.order_id = o.id),
               o.created_at + interval '15 minutes') + interval '10 minutes' < now()
GROUP BY 1;
```

**Expiry.** An order can be paid until its payment expires plus `JOB_CHECKOUT_EXPIRY_GRACE_SEC`
(600). Only this job gives the stock of unpaid orders back. An order with a transfer proof waits
longer ([Manual bank transfer orders](#manual-bank-transfer-orders)). The counter
`reservations_anomalous` and the warning `reservation_anomaly` mean that a paid order has a
reservation that was never committed: look at `payment_events` of the order.

**Tracking.** `shipments.track_next_poll_at IS NULL` means that polling stopped; `track_last_error`
says why (`stopped: delivered`, `stopped: max_age`, ...) or holds the last error of the carrier. A
parcel the carrier does not know yet counts as `no_tracking_data` and is asked again later. To poll
a parcel again:
`UPDATE shipments SET track_next_poll_at = now(), track_attempts = 0, track_last_error = NULL WHERE id = '<id>' AND tenant_id = '<tenant>';`

**Recommendations.** `batches_deferred` counts batches that met a product being deleted; the next
run repeats them. `surplus_views_deleted` means that a store got more than 500,000 guest views in
30 days: look for one address in the access log. A store with 230,000 orders and 860,000 views took
25 seconds.

## Late payments

Alert: `PaymentRefundNeeded`. A provider reported a payment for an order that is `EXPIRED`,
`CANCELLED` or already paid (`reason="order_not_payable"`), or staff cancelled a paid order
(`reason="order_cancelled"`, see [Cancelled paid orders](#cancelled-paid-orders)). The payment is
recorded as `PAID`. The order and its stock, which was given back, stay as they are.

1. `GET /api/v1/admin/payments/refund-needed` lists the payments of a store (admin: Refunds). The
   log line is `payment.late: payment captured for an order that is no longer payable; refund required`.
2. Refund the listed `amount` in the provider's dashboard, of the payment with the listed `reference`: an order that was
   paid twice has two. Not when the payment has `reversed: true`: go on with step 3 and pay nobody. The provider took that
   money back already, or it pays for goods that were sent. Not with `refundInProgress: true` either: finish the refund of
   the return first (`GET /api/v1/admin/returns`).
3. Record it with `POST /api/v1/admin/payments/{id}/mark-refunded`. This does not call the provider.
   `409 NOT_REFUNDABLE` for a listed payment means that the refund of a return is in progress: finish
   that one first (`GET /api/v1/admin/returns`).
4. Tell the customer. Nothing is sent automatically.

`payment_events` has a row with `"event": "webhook.duplicate_capture"` for a second payment of a
paid order. Many late payments at once: the callbacks arrive too late, see `toko_payment_late_total`
by provider and the provider's dashboard.

## Cancelled paid orders
Cancelling a `PAID` order (`PATCH /api/v1/admin/orders/{id}/status` with `CANCELLED`) returns its stock and flash-sale quota in the same transaction and never calls the payment provider. The captured payment stays `PAID` until staff have refunded it.
Refund and record it as for a [late payment](#late-payments).

A transfer proof can also be left behind when the customer cancels: the log line and the event `payment.proof_unreviewed`
(`source: customer`) name the order. Check the bank statement and send the money back if it arrived.

## The database grows fast
Alert `DatabaseGrowsFast`: more than 5 GB in a day (`toko_database_size_bytes`, measured by the job `housekeeping` every
hour). A full disk stops PostgreSQL, and with it the shop. See also `df -h` on its host.
1. Which table:
   ```sql
   SELECT relname, pg_size_pretty(pg_total_relation_size(oid)) FROM pg_class WHERE relkind = 'r' ORDER BY pg_total_relation_size(oid) DESC LIMIT 10;
   ```
2. A large import or index explains it once. `audit_logs`: see who writes, and set a period (OP-13):
   ```sql
   SELECT ip, action, count(*) FROM audit_logs WHERE created_at > now() - interval '1 day' GROUP BY 1, 2 ORDER BY 3 DESC LIMIT 10;
   ```
   `payment_proofs`, `support_messages` and `product_questions` name the user. Block the address at the proxy; cancel
   the orders of an account that only holds stock.

## Refunds that fail later
A provider can accept a refund (`PENDING`) and give it up days later, for example because the account is closed. The refund
is recorded at once; the worker job `refunds` asks the provider every hour (`JOB_REFUNDS_INTERVAL_SEC`) for up to 60 days. When it failed:
- The return is `APPROVED` again with a failed refund (`CANCELLED` when the customer has opened another return since: refund
  that one), and the payment has the amount back. Staff with `refunds:write` get
  the notification `refund.failed`, the log has `refund.failed`, and the alert `PaymentRefundNeeded` fires with the reason `refund_failed`.
- Repeat the refund on the return, or pay the customer by hand and send `{"method": "manual"}`. The customer was told that the
  money is on its way, so write to them.
- With the loyalty program on, the points that were taken for the refund stay taken. They fit again when the refund is
  repeated; when the return is closed without one, tell the customer.
- `refund follow-up: the gateway did not tell` for days: look the refund up in the provider's dashboard.

## Payments under review or taken back
- **Under review:** Midtrans has the money of a card but its fraud check asks somebody to decide (`capture` with `challenge`). The
  order waits up to 48 hours instead of expiring. Accept or deny the payment in the Midtrans dashboard; the next
  notification settles or ends the order.
- **Taken back:** the log line `payment.reversed` means that a captured payment was cancelled or charged back at the provider.
  Nothing changes by itself; staff get the notification `payment.reversed`, and the order cannot be
  packed or shipped any more (`409 PAYMENT_REVERSED`). Cancel it, also a packed one, with `PATCH /api/v1/admin/orders/{id}/status`. That puts the payment on the list of refunds;
  close it there with `POST /api/v1/admin/payments/{id}/mark-refunded` and **do not** pay the customer: the provider did.
  An order that was shipped or delivered cannot be cancelled. The loss is then not recorded here, and the reports go on
  counting the order as sold: keep it in your books. If the provider pays after all, for example after a dispute, the
  customer orders again and staff confirm the payment of the new order. When "pembayaran kedua" was taken back, the order is still paid.
- **Refunded in the provider's dashboard** instead of here: a full refund is like a payment that was taken back. A part is only
  announced: orders and reports here do not know of it. When a return exists, record the refund on it with
  `{"method": "manual"}`, and with its `"amount"` when it was a part; then orders, reports and points are right.
- **A part taken back, or a chargeback after a refund:** staff are told, and the order does not change. Dispute it in the
  provider's dashboard; the loss is not recorded here.

## Payment amount mismatch
Alert `PaymentAmountMismatch` (`toko_payment_amount_mismatch_total{provider}`): a `PAID` callback with a valid signature was refused with `400 AMOUNT_MISMATCH`, because its amount is missing or is not the amount the payment was created with. Nothing was changed: the order is still unpaid here and expires as usual. The counter increases on every delivery, and providers retry a refused callback, so one payment can count several times.
- Find it: warn log `payment.amount_mismatch: PAID callback refused` with `order_id`, `payment_id`, `tenant_id`, `provider`, `expected_amount` and `callback_amount` (`0` = missing or not whole rupiah).
- Look the transaction up in the provider dashboard and compare the amount received with `expected_amount`.
  - The full amount was received: settle the order with `POST /api/v1/admin/orders/{id}/confirm-payment` (`{"method": "gateway", "note": "<the provider's transaction id>"}`) while it is `PENDING_PAYMENT`. If it has already expired, refund the customer in the dashboard.
  - A different amount was received: refund it in the dashboard and ask the customer to pay again.
  - No money was received: do not confirm the order. Check who sent the callback (request logs of `POST /api/v1/webhooks/payment/{provider}`) and rotate the provider's callback token or server key.
- Many orders at once: the provider changed its callback format, or the account adds fees to the amount. Check the provider's changelog and account settings.

## Manual bank transfer orders
Customers paying by manual transfer upload a proof (`POST /api/v1/payments/{orderId}/proof`). An order with a proof is not expired for `JOB_CHECKOUT_PROOF_HOLD_HOURS` (default 72 h) counted from the **first** proof; re-uploading does not extend the hold. Stock stays reserved meanwhile.
- Confirm a verified transfer with `POST /api/v1/admin/orders/{id}/confirm-payment` (optional `{"note": "..."}`). The money is recorded as a payment of its own next to the provider's, whose open payment link is closed. Use `"method": "gateway"` only for money that the provider has: a refund then goes through the provider. For the refund of a transfer, first transfer the money back, then record it with `POST /api/v1/admin/returns/{returnId}/refund` and `{"method": "manual"}`. It settles the order like a provider `PAID` callback (order `PAID`, stock and flash-sale quota committed, voucher settled, `order.paid` email/notification) and is audit-logged. It answers `409 INVALID_STATE` when the latest payment was refunded or a payment of the order was partially refunded. `PATCH .../status` cannot set `PAID`.
- Reject a bogus proof by cancelling: `PATCH /api/v1/admin/orders/{id}/status` with `{"status":"CANCELLED"}`. Its stock and flash-sale quota are released in the same transaction.
- If nobody confirms within the hold, the order expires with the normal `payment.expired` / `order.canceled` notifications (never silently, however old the order is). Because the customer very likely sent money, the job also logs the warning `payment.proof_unreviewed: order expired with an unconfirmed transfer proof; review the transfer and refund if received` (with `order_id`, `tenant_id`, `proof_count`, `first_proof_at`), counts `orders_expired_proof_unreviewed`, and emits the ops-only domain event `payment.proof_unreviewed` (no customer email or in-app notification). Check the bank statement for each one; refund received transfers by hand and contact the customer:
  ```sql
  SELECT aggregate_id AS order_id, payload->>'orderNumber' AS order_number, payload->>'firstProofAt' AS first_proof_at, occurred_at
  FROM domain_events WHERE topic = 'payment.proof_unreviewed' ORDER BY occurred_at DESC;
  ```
- Proof uploads for non-pending orders return `409 INVALID_STATE`.

## Refund with an unknown outcome

A refund whose request got no answer stays `PENDING` with `provider_status='UNKNOWN'`, and
`PATCH /api/v1/admin/returns/{returnId}` answers `409 RETURN_REFUND_PENDING`. Send the refund again
(`POST /api/v1/admin/returns/{returnId}/refund`): it looks the first one up at the provider before
it sends anything. Only when the provider's dashboard shows that there is no refund, set the row by
hand:

```sql
UPDATE refunds SET status = 'FAILED', updated_at = now()
WHERE id = '<id>' AND status = 'PENDING' AND provider_status = 'UNKNOWN' AND settled_at IS NULL;
```

## Checkout attempts

`POST /checkout` stores its `Idempotency-Key` on the order (`orders.idempotency_key`), so a repeated request returns the same order.

- `toko_checkout_without_idempotency_key_total` counts checkouts without a key. When it stays flat for a week, switch on `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY` (OP-06 in `docs/OPERATOR_TODO.md`).
- `toko_checkout_replayed_total` counts repeated attempts. A sudden rise means that clients time out before checkout answers: check checkout latency and the payment provider.
- Order numbers come from `order_number_counters`, one row per UTC day. Numbers may have gaps.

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

## Experiments

`experiment_exposures_total` by `result` counts what the storefront sends. Many `wrong_variant`
(`409`) mean that the storefront keeps the answer of `GET /features` after a sign-in. After
`JWT_SECRET` is changed everybody keeps their variant, but a visitor who comes back is counted a
second time.

## Two-factor sign-in and sessions

Staff who lost their phone sign in with a recovery code and set it up again. Without a recovery code, an operator switches it off after checking who is asking, on a channel other than email:
```sql
DELETE FROM user_two_factor WHERE user_id = (SELECT id FROM users WHERE email = '<address>') RETURNING user_id;
```
The next sign-in needs only the password. Ask the person to set it up again.
- `TWO_FACTOR_ENCRYPTION_KEY` lost or changed: the log says `open two-factor secret` and every code fails. Put the old key back. If it is gone, delete the rows as above for each account; recovery codes depend on the same key.
- Many log lines `an exchanged refresh token was used again; session ended` (`toko_auth_refresh_token_reuse_total`): a copied refresh cookie, or a client that keeps an old one. One user: ask them to change the password, which ends every session. Many users right after a storefront release: look at that release first.

## Courier callbacks

`POST /api/v1/webhooks/shipping/{courier}` changes the status of parcels and orders. Couriers must
send `SHIPPING_WEBHOOK_SECRET` in the header `X-Webhook-Secret`; other requests get `401`. Without
the variable the API accepts callbacks only when `APP_ENV=development`, and logs
`SHIPPING_WEBHOOK_SECRET is not set` at the start. To change the secret, change it here and at the
courier at the same time. Requests with the old one get `401` until then.

## Xendit callbacks

`POST /api/v1/webhooks/payment/xendit` accepts a callback only when its header `x-callback-token`
equals `XENDIT_CALLBACK_TOKEN` (Xendit dashboard: Settings, Webhooks). With
`PAYMENT_PROVIDER=xendit` the API does not start without the variable (OP-03 in
[OPERATOR_TODO.md](../OPERATOR_TODO.md)). With another provider every Xendit callback gets
`401 INVALID_SIGNATURE` until it is set, so keep it while old Xendit invoices can be paid. Change
the token in the dashboard and here at the same time and restart the API; Xendit repeats the
callbacks that got `401` in between.

## Flash sale sold out early

There is no alert. A sale never sells more than its quota: the database refuses it. The quota also
counts orders that wait for payment, so "sold out" can end when they expire.

```sql
SELECT p.title, i.stock_limit, i.sold_count,
       COALESCE(sum(o.qty) FILTER (WHERE o.status = 'RESERVED'), 0) AS waiting_for_payment,
       COALESCE(sum(o.qty) FILTER (WHERE o.status = 'COMMITTED'), 0) AS paid
FROM flash_sale_items i
JOIN flash_sale_campaigns c ON c.id = i.campaign_id
JOIN products p ON p.id = i.product_id
LEFT JOIN flash_sale_order_items o ON o.flash_sale_item_id = i.id
WHERE c.id = '<id>' AND c.tenant_id = '<tenant>'
GROUP BY i.id, p.title;
```

- Many `waiting_for_payment` that do not go away: `checkout_expiry` does not run
  ([Periodic jobs](#periodic-jobs-worker)).
- More quota: `PATCH /api/v1/admin/flash-sales/{id}` with `items`. The list replaces the old one, so
  send every item with its `id`, `productId`, `salePrice` and the new `stockLimit`.
- Stop the sale: `PATCH` with `{"status": "ENDED"}`.

## New store

A platform administrator (global role `admin`) creates a store with `POST /api/v1/onboarding` (`{"name": "...", "slug": "..."}`)
and becomes its owner. With `STORE_SIGNUP_ENABLED=true` every signed-in user can. The answer holds its id.

- The storefront or the admin shows nothing, or `MISSING_TENANT`: every request must carry the id of
  the store in the header `X-Tenant-ID`, or go to a host that is the slug of the store in front of the host in `PUBLIC_BASE_URL`.
- `SELECT id, slug, status, timezone FROM tenants WHERE slug = '<slug>';`. The periodic jobs skip
  stores whose `status` is not `active`. Reports use `timezone`, which is `UTC` for a new store:
  `UPDATE tenants SET timezone = 'Asia/Jakarta', updated_at = now() WHERE id = '<tenant>';`

## Popularity refresh job (`product_sales`)

The worker counts the sold products of every store again at its start and every
`PRODUCT_SALES_REFRESH_SEC` (300; `0` switches it off), for the order "popular". Paid orders that were
not cancelled count. The log line is `popularity refresh complete`, or `popularity refresh failed`.

- `skipped` are stores left for the next run: another worker counts them, or a product was deleted at
  that moment.
- The table can be thrown away: `TRUNCATE product_sales;` and a restart of the worker build it again.
  Do not change its rows by hand. Payments do not write to it, so that many payments of one product
  do not wait for each other.

## Product alerts

The API tells customers that a product is back or cheaper (`product_alerts`) and queues the mail
(`product_alert_emails`), every 15 seconds and right after a change of stock or price. Several
processes may do it at the same time.

- Alerts that wait. A number that grows while nothing is `started` means that the job fails; look for
  `drain product alerts` in the log of the API:
  ```sql
  SELECT count(*) AS waiting, min(created_at) AS oldest, count(last_attempt_at) AS started
  FROM product_alert_events WHERE processed_at IS NULL;
  ```
- Mails that wait or were given up after 6 attempts; `last_error` holds the reason:
  ```sql
  SELECT count(*) FILTER (WHERE delivered_at IS NULL AND failed_at IS NULL) AS waiting,
         count(*) FILTER (WHERE failed_at IS NOT NULL) AS given_up
  FROM product_alert_deliveries;
  ```
  Send them again within 7 days, before they are deleted:
  `UPDATE product_alert_deliveries SET failed_at = NULL, attempts = 0, next_attempt_at = now() WHERE failed_at IS NOT NULL;`
- To stop only these mails: `NOTIFY_EMAIL_TOPIC_ALERT_BACK_IN_STOCK=false` and
  `NOTIFY_EMAIL_TOPIC_ALERT_PRICE_DROP=false` for both services.

## Search scaling limits

`GET /api/v1/products?q=` accepts 200 characters. When nothing matches, it looks for similar words
(3 to 64 characters), for at most about one second. After that it answers with an empty list and logs
`catalog fuzzy search timed out; returning full-text result`. Many of these lines mean that the
catalog has become too large for this search. With 20,000 products in a store, common words took 42 ms and
similar titles 100 to 120 ms; both grow with the number of products.

## Migrations

### Migrations 000071-000114 (vouchers to foreign keys)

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
| 000088 | new table `low_stock_alerts` | its foreign keys lock `tenants`, `products` and `product_variants` against writes, milliseconds |
| 000089, 000092 | nullable or constant-default columns on `support_tickets`, `user_privacy_preferences` and `carts`, new table `marketing_messages` | ACCESS EXCLUSIVE on the three tables, milliseconds |
| 000090, 000091, 000094, 000095 | new tables for recommendations, experiments, loyalty programs and bundles | their foreign keys lock the tables they point to (`tenants`, `users`, `products`, `product_variants`, `orders`, `carts`) against writes, milliseconds; 000095 one table at a time |
| 000100 | nullable `bundles.deleted_at` | ACCESS EXCLUSIVE on `bundles`, milliseconds |
| 000101 | new table `product_ratings`, filled from `reviews` and kept by a trigger | `reviews` against writes while the ratings are added up: 1 to 3 s for 230 000 reviews |
| 000103 | index on `domain_events` for the events that hold a customer's mail address | built `CONCURRENTLY`; writes continue |
| 000104 | nullable `payments.provider_reference` | ACCESS EXCLUSIVE on `payments`, milliseconds |
| 000105 | nullable `users.tokens_valid_from` | ACCESS EXCLUSIVE on `users`, milliseconds |
| 000106 | index on the open carts of a customer, built concurrently | none that a request waits for |
| 000107 | index on the refunds of an order, built concurrently | none that a request waits for |
| 000108 | index on the browsers of push subscriptions, built concurrently | none that a request waits for |
| 000109 | index on products by the time they became visible, built concurrently | none that a request waits for |
| 000110 | trigger on `products`, when one is published | SHARE ROW EXCLUSIVE on `products`, milliseconds |
| 000111-000114 | indexes on foreign keys of `webhook_dlq`, `orders`, `inventory_reservations` and `cart_items`, built concurrently | none that a request waits for |
| 000072, 000074, 000076, 000079, 000080, 000084, 000093, 000096-000099, 000102 | indexes on `voucher_usages`, `orders`, `loyalty_transactions`, `payments`, `refunds`, `domain_events`, `carts`, `shipments`, `payment_events` and `reviews` | built `CONCURRENTLY`; writes continue |

Renaming a category or brand writes the search text of its products at once, and checkouts of these products wait (3.5 s for
18,000 products). Rename a very large one at a quiet time.

After 000086 the worker writes the search text of all products once, 500 at a time, together with the popularity refresh (`PRODUCT_SALES_REFRESH_SEC`; not when that is `0`). Until then the search finds older products by title and description only. Progress: `SELECT count(*) FROM products WHERE search_version IS NULL`.

When one fails: [When a migration fails](#when-a-migration-fails).

### Migrations 000040-000070 (older databases)

Skip this part when `./bin/migrate version` prints 70 or more. It matters for a database that stayed
behind, or for a restored old backup. Failures are handled as described in
[When a migration fails](#when-a-migration-fails), migrations 000041/000042 included.

**Large catalogs, 000049 and 000050 (more than about 20,000 products).** 000050 fills the search text
of all products and builds two indexes. Product changes, carts and checkouts wait until it is done:
about 5 seconds for 20,000 products, and longer with more. To avoid that, do the work before the
deploy:

1. Run the file `migrations/000049_products_search_trgm_simple.up.sql` by hand in one transaction
   (`psql "$DATABASE_URL" -1 -f <file>`). Leave `schema_migrations` alone; the deploy runs the file
   again and finds everything in place.
2. Repeat until it prints `UPDATE 0`:
   ```sql
   UPDATE products SET search_vector_simple = setweight(to_tsvector('simple', coalesce(title, '')), 'A') || setweight(to_tsvector('simple', coalesce(description, '')), 'B')
   WHERE id IN (SELECT id FROM products WHERE search_vector_simple IS NULL LIMIT 1000);
   ```
3. Only then build the indexes, and check that no index is invalid (query in
   [When a migration fails](#when-a-migration-fails)). 000050 does not fill anything once they exist.
   ```sql
   CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_products_search_simple ON products USING GIN (search_vector_simple);
   CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_products_title_trgm ON products USING GIN (title gin_trgm_ops);
   VACUUM ANALYZE products;
   ```

`products search index is INVALID`: drop that index, build it as in step 3, then
`./bin/migrate.new force 49` and deploy again.

### Migrations 000057-000070 (per-tenant catalog and voucher uniqueness)

Product and category slugs, brand names and slugs, variant SKUs and voucher codes become unique per
store instead of in the whole database.

**Large catalogs (more than 50,000 variants).** 000058 refuses to run while variants have no
`tenant_id`, because checkout would wait for the whole backfill (about 10 seconds for 200,000
variants). Do it before the deploy:

1. Run `migrations/000057_product_variants_tenant_id.up.sql` by hand in one transaction, unless the
   deploy already applied it. Leave `schema_migrations` alone.
2. Save this block as `backfill.sql` and run it with
   `PGOPTIONS='-c statement_timeout=0' psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -f backfill.sql`, not
   inside a transaction. It commits after every 1000 variants. After an error run it again.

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

3. `SELECT count(*) FROM product_variants WHERE tenant_id IS NULL;` must print 0. If the deploy
   already failed at 58: `./bin/migrate.new force 57`, then deploy again.

**`per-tenant unique index on <table> is missing or INVALID`.** The index of an earlier file was not
finished. Drop it, `force` to the version before the file that builds it, and deploy again.

**Going back below 70** is possible only while no two stores share a value. Find the values first, and
rename one side:

```sql
SELECT slug, count(*) FROM products GROUP BY slug HAVING count(DISTINCT tenant_id) > 1;
```

The same for `categories.slug`, `brands.name`, `brands.slug`, `product_variants.sku` and
`vouchers.code`. A release older than 70 looks a voucher up by its code alone, so it can apply the
voucher of another store when two stores share a code.
