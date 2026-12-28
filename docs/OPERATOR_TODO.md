# Operator to-do

Work on the production system that a person has to do: it needs accounts, keys, decisions or access
to the production host. The code for all of it is finished.

Production is one host with the services `toko-api` and `toko-worker`. Their settings are in
`/opt/toko-api/.env`, one `NAME=value` per line. "Set a variable" below means: change that file,
then restart the services that are named, and look at the log (the same for `toko-worker`):
`journalctl -u toko-api --since '5 min ago' -o cat | grep -E '"level":"(warn|error|fatal)"|panic'`. A missing or
dangerous value keeps a program from starting, and the last lines say why. A number, duration or switch that it
cannot read (`12%`, `365d`) is ignored: `the value of this setting cannot be read and is ignored`, with its name.

```sh
sudo systemctl restart toko-api toko-worker
```

SQL runs on the host with `psql "$DATABASE_URL"`; the [runbook](ops/RUNBOOK.md#the-host) shows how to
set `DATABASE_URL` there. The deploy copies only programs, so copy the files named here from a
checkout of the repository: `scp -r docs/ops/reports scripts/ops <user>@<host>:/opt/toko-api/`, and run them in `/opt/toko-api`.

`WEB-..` are entries of [WEB_HANDOFF.md](WEB_HANDOFF.md), the changes in the storefront.

## Order

| When | Entry | Needed? |
|---|---|---|
| 1. Before the release | [OP-30](#op-30-use-accounts-of-your-own) Accounts of your own; do this first | yes |
| | [OP-16](#op-16-back-up-the-database-every-night) Back up the database; at least one backup | yes |
| | [OP-15](#op-15-prepare-the-host-for-the-release-check) Prepare the host for the release check | yes |
| | [OP-10](#op-10-name-the-proxies-in-front-of-the-api) Name the proxies; without it all shoppers share the daily limits of one address | only with a proxy on another machine |
| | [OP-03](#op-03-set-the-xendit-callback-token-before-the-release) Xendit callback token | only with Xendit |
| | [OP-12](#op-12-check-webhook-endpoints-on-private-addresses) Webhooks to private addresses | only with such endpoints |
| 2. The release | [OP-01](#op-01-release-the-delivery-branch) Release the delivery branch | yes |
| 3. The same day | [OP-31](#op-31-show-staff-how-to-confirm-a-transfer) How to confirm a transfer | with bank transfers |
| | [OP-02](#op-02-keep-periodic-jobs-switched-on) Periodic jobs on | yes |
| | [OP-20](#op-20-keep-queued-work-in-redis) Keep queued work in Redis | yes |
| | [OP-11](#op-11-protect-the-metrics-endpoint) Protect the metrics | unless the proxy blocks `/metrics` |
| 4. The same week | [OP-18](#op-18-collect-the-metrics-and-load-the-alerts) Metrics and alerts | yes |
| | [OP-17](#op-17-recover-to-a-point-in-time) Recover to a point in time | recommended |
| | [OP-28](#op-28-set-the-request-limits-for-the-real-traffic) Request limits for the real traffic | recommended |
| | [OP-04](#op-04-correct-recorded-voucher-usage), then [OP-05](#op-05-reserve-vouchers-at-checkout) Voucher limits | recommended |
| | [OP-07](#op-07-validate-the-loyalty-balance-constraint) Check loyalty balances | recommended |
| | [OP-19](#op-19-send-webhook-deliveries-again-that-stayed-failed) Old failed webhooks | only with webhook endpoints |
| | [OP-29](#op-29-decide-where-traces-go) Traces | optional |
| 5. Decisions | [OP-13](#op-13-decide-how-long-audit-logs-are-kept) How long audit logs are kept | yes |
| | [OP-08](#op-08-decide-how-loyalty-balances-move-to-tenants) Loyalty points per store | before a second store gives points |
| 6. When the storefront is ready | [OP-06](#op-06-require-an-idempotency-key-on-checkout) Require a key on checkout | recommended |
| | [OP-09](#op-09-allow-two-factor-sign-in-for-staff) Two-factor sign-in for staff | recommended |
| | [OP-14](#op-14-switch-on-image-uploads) Image uploads | optional |
| | [OP-21](#op-21-switch-on-the-newsletter-confirmation) Newsletter confirmation | optional |
| | [OP-22](#op-22-switch-on-live-order-status-and-support-chat) Live order status and chat | optional |
| | [OP-23](#op-23-switch-on-cart-reminders) Cart reminders | optional |
| | [OP-24](#op-24-switch-on-bundles-and-quantity-prices) Bundles and quantity prices | optional |
| | [OP-25](#op-25-switch-on-the-loyalty-program-and-referrals) Loyalty program and referrals | optional |
| | [OP-26](#op-26-switch-on-the-new-recommendations) Recommendations | optional |
| | [OP-27](#op-27-switch-on-feature-flags-and-experiments) Feature flags and experiments | optional |

The entries follow in the order of their numbers. Remove an entry when it is done and verified.

## OP-01 Release the delivery branch

- **What:** merge `claude/relaxed-sagan-21181s` from `sales-leadgeeks/toko-api` into `main` of
  `noah-isme/toko-api`.
- **Why:** the work was done in the fork. A push to `main` of `noah-isme/toko-api` is what deploys to
  production.
- **Before:** OP-30, OP-16 (at least one backup), OP-15, OP-10, OP-03 and OP-12. On the host,
  `cd /opt/toko-api && ./bin/migrate version` prints `current schema: version 70`. With a lower number
  read [Migrations 000040-000070](ops/RUNBOOK.md#migrations-000040-000070-older-databases) first; the
  release applies 000071 to 000114. Do not release during the nightly backup: `pg_dump` holds locks
  that make a migration give up.
  1. Build one index before, while the shop is open. Without it the order list of the running
     release holds tables for seconds and can stop the migrations:
     `psql "$DATABASE_URL" -c 'CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_shipments_order ON shipments (order_id)'`
     Afterwards `SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;` must return nothing. If it names
     the index, drop it (`DROP INDEX CONCURRENTLY idx_shipments_order`) and build it again.
  2. A subdomain now selects the store with that slug. This must return nothing; give such a store
     another slug first:
     `SELECT id, slug, name FROM tenants WHERE slug IN ('admin','api','app','assets','cdn','mail','media','smtp','static','www');`
  3. The running release changes the price of a product in the lists only, not in the cart, which
     charges the price of the variant. List the products that show a price nobody pays:
     `SELECT p.id, p.slug, p.price AS shown, array_agg(v.price ORDER BY v.price) AS charged FROM products p JOIN product_variants v ON v.product_id = p.id WHERE p.status = 'published' GROUP BY p.id HAVING bool_and(v.price <> p.price);`
     Decide for each which price is right, and use `POST /api/v1/admin/products/bulk/price`. When the
     charged ones are right, send the lowest with `"applyTo": "product"`. When the shown one is right and
     there is one charged price, send the shown one with `"applyTo": "both"`; that gives **all** variants
     this price, so correct variants with different prices one by one (`variantId`).
  4. If the periodic jobs are on already, the new job `housekeeping` starts right after the release. It deletes
     expired sessions, what is in guest carts 90 days after they expired, and failed tasks older than
     `QUEUE_DLQ_RETENTION_DAYS` (90). A value of that variable in an old `.env` was ignored before and
     counts now.
  5. `grep PRICING_TAX_RATE_BPS /opt/toko-api/.env`: with `0` the running release charges 11 % all the same, and the
     new one charges no tax. Remove the line if the tax is right as it is.
  6. Tell staff: cancelling a paid order now puts its goods back into stock. Until the release they do that
     by hand; whoever goes on would count the goods twice.
- **How:** open a pull request from the branch of the fork, wait for CI, and merge it at a quiet time.
- **Verify:** the run "Deploy Production" is green and its log ends with `Released`.
  `curl -fsS https://<api-host>/health/ready` answers `{"db":"ok","redis":"ok"}`. Place an order.
- **Afterwards:** change the released entries in [WEB_HANDOFF.md](WEB_HANDOFF.md) from `planned` to
  `live`.
- **Roll back:** the deploy puts the previous release back by itself when the new one does not start.
  Later: first by hand on the host, which is the only quick way, then on `main`. Both are in
  [Release and rollback](ops/RUNBOOK.md#release-and-rollback). A plain `git revert` cannot be deployed: it
  removes migrations the database has. The new migrations only add to the
  schema, so they stay. Mails with a reset or confirmation link sent by the new release no longer work then.

## OP-02 Keep periodic jobs switched on

- **What:** set `WORKER_JOBS_ENABLED=true` for `toko-worker`. The default is `false`.
- **Why:** the periodic jobs end unpaid orders. Without them the stock of unpaid orders stays reserved,
  orders are not ended, and most features below do nothing.
- **When:** after the release: it brings the index that makes this fast.
- **How:** `grep WORKER_JOBS_ENABLED /opt/toko-api/.env` shows whether it is set already. If it is not, look at
  two things first:
  1. Orders with a transfer proof. Those whose first proof is older than three days are ended in the first
     run, and the customer gets a mail. Confirm or cancel them before (OP-31):
     ```sql
     SELECT o.id, o.order_number, o.pricing_total, min(p.created_at) AS first_proof FROM orders o JOIN payment_proofs p ON p.order_id = o.id
     WHERE o.status = 'PENDING_PAYMENT' GROUP BY o.id ORDER BY first_proof;
     ```
  2. How many old orders will expire: "Switch on again after a long pause" in the
     [runbook](ops/RUNBOOK.md#periodic-jobs-worker).

  Then set the variable and run `sudo systemctl restart toko-worker`.
- **Verify:** `journalctl -u toko-worker -o cat | grep '"job":"checkout_expiry"' | tail -1` shows
  `"status":"success"` from the last minute.
- **Roll back:** set it to `false` and restart the worker.

## OP-03 Set the Xendit callback token before the release

- **What:** set `XENDIT_CALLBACK_TOKEN` in the environment of `toko-api` **before** the
  release is deployed, if `PAYMENT_PROVIDER=xendit` or if Xendit invoices created earlier
  can still be paid. Nothing to do when Xendit was never used.
- **Why:** Xendit callbacks are accepted only with this token. With
  `PAYMENT_PROVIDER=xendit` and no token the API refuses to start, and the deploy puts the
  previous release back.
- **How:** copy the callback verification token from the Xendit dashboard (Settings,
  Webhooks). Add `XENDIT_CALLBACK_TOKEN=<token>` to `/opt/toko-api/.env`. No restart is
  needed before the deploy; the deploy restarts the service.
- **Verify:** before the deploy,
  `grep -c '^XENDIT_CALLBACK_TOKEN=.' /opt/toko-api/.env` prints `1`. After it,
  `systemctl is-active toko-api` prints `active`, and a test webhook sent from the Xendit
  dashboard is not answered with `401` (a test invoice that does not exist here gets `400`
  or `404`).
- **Roll back:** the previous release reads the same variable, so leave it set. If the
  API does not start (`journalctl -u toko-api` shows `XENDIT_CALLBACK_TOKEN is required`),
  add the token and run `sudo systemctl restart toko-api`.

## OP-04 Correct recorded voucher usage

- **What:** bring `vouchers.used_count` in line with the recorded uses.
- **Why:** usage limits are checked against this counter. It must equal the uses on
  record before OP-05.
- **How:** run the read-only report first:
  `psql "$DATABASE_URL" -f reports/voucher_usage_drift.sql`. It needs the schema of the
  release (OP-01). If it lists vouchers, review them, then run in one transaction
  (checkouts with a voucher wait for a moment):

  ```sql
  BEGIN;
  SET LOCAL lock_timeout = '5s';
  CREATE TABLE IF NOT EXISTS voucher_used_count_backup AS
    SELECT id, used_count, now() AS saved_at FROM vouchers;
  LOCK TABLE vouchers IN EXCLUSIVE MODE;
  UPDATE vouchers v
  SET used_count = (SELECT count(*) FROM voucher_usages vu
                    WHERE vu.voucher_id = v.id AND vu.status IN ('RESERVED', 'USED'));
  COMMIT;
  ```

- **Verify:** the report lists nothing. Later: `DROP TABLE voucher_used_count_backup;`
- **Roll back:** `UPDATE vouchers v SET used_count = b.used_count FROM
  voucher_used_count_backup b WHERE b.id = v.id;`

## OP-05 Reserve vouchers at checkout

- **What:** set `VOUCHER_RESERVE_AT_CHECKOUT=true` for `toko-api`.
- **Why:** a voucher use is then counted when the order is created, so limits also
  hold for orders that wait for payment.
- **When:** after the release that contains it runs on both `toko-api` and
  `toko-worker`, periodic jobs are on (OP-02), and the report of OP-04 is empty.
- **How:** set the variable and run `sudo systemctl restart toko-api`.
- **Verify:** place an order with a voucher and leave it unpaid.
  `SELECT status FROM voucher_usages ORDER BY used_at DESC LIMIT 1;` shows
  `RESERVED`, and `RELEASED` after the order expired. The report of OP-04 stays empty.
- **Roll back:** set it to `false` and restart `toko-api`. Reservations that exist are
  still used or released normally. Do not go back to binaries older than this
  release while `RESERVED` rows exist.

## OP-06 Require an Idempotency-Key on checkout

- **What:** set `CHECKOUT_REQUIRE_IDEMPOTENCY_KEY=true` for `toko-api`.
- **Why:** with a key, a repeated checkout always returns the same order.
- **When:** after the storefront has adopted WEB-02 in `docs/WEB_HANDOFF.md` and
  `increase(toko_checkout_without_idempotency_key_total[7d])` is 0 in Prometheus (OP-18).
- **How:** set the variable and run `sudo systemctl restart toko-api`.
- **Verify:** place an order in the storefront. A request without the header answers
  `400 IDEMPOTENCY_KEY_REQUIRED`.
- **Roll back:** set it to `false` and restart.

## OP-07 Validate the loyalty balance constraint

- **What:** validate `loyalty_profiles_points_nonnegative`.
- **Why:** the constraint already checks every new write. Validating it confirms the
  rows that existed before.
- **How:** check first, read only:
  `SELECT user_id, points FROM loyalty_profiles WHERE points < 0;`
  If it returns rows, show them to the store owner. To set them to 0, with a line in the
  customer's history:

  ```sql
  BEGIN;
  INSERT INTO loyalty_transactions (user_id, points, type, description)
    SELECT user_id, -points, 'adjusted', 'Balance corrected' FROM loyalty_profiles WHERE points < 0;
  UPDATE loyalty_profiles SET points = 0 WHERE points < 0;
  COMMIT;
  ```

  When the check returns nothing:
  `ALTER TABLE loyalty_profiles VALIDATE CONSTRAINT loyalty_profiles_points_nonnegative;`
- **Verify:** `SELECT convalidated FROM pg_constraint WHERE conname =
  'loyalty_profiles_points_nonnegative';` returns `t`.
- **Roll back:** nothing to undo. Validation changes no data and blocks no writes.

## OP-08 Decide how loyalty balances move to tenants

- **What:** review the impact report and choose how existing balances are assigned.
- **Why:** [ADR-012](adr/012-loyalty-per-tenant.md) gives each store its own loyalty
  balance. Which store owns an existing balance is a business decision, so the data
  migration waits for it.
- **How:** run the read-only report:
  `psql "$DATABASE_URL" -f reports/loyalty_per_tenant_impact.sql`, then choose one of the
  options in the ADR and record the choice there. Until then only one store should give
  points (OP-25).
- **Verify:** the ADR names the chosen option and its date. The migration can then be
  written and tested.
- **Roll back:** nothing changes until the migration is released.

## OP-09 Allow two-factor sign-in for staff

- **What:** set `TWO_FACTOR_ENCRYPTION_KEY` and `STAFF_2FA_ENABLED=true` in the
  environment of `toko-api`.
- **Why:** staff can then protect their account with an authenticator app. The key
  encrypts the secrets in the database.
- **How:** create the key once with `openssl rand -base64 32` and keep a copy in the
  password manager. Set both variables, then `sudo systemctl restart toko-api`. The
  API does not start with a key of the wrong length.
- **When:** after the storefront has released WEB-20.
- **Verify:** `GET /api/v1/auth/2fa` as a staff member answers `"available": true`.
- **Roll back:** set `STAFF_2FA_ENABLED=false`. Accounts that already use it keep
  needing a code, so keep the key. A changed key locks these accounts: see
  the [runbook](ops/RUNBOOK.md#two-factor-sign-in-and-sessions).

## OP-10 Name the proxies in front of the API

- **What:** set `TRUSTED_PROXIES` in the environment of `toko-api` when a proxy that
  is not on the same machine (a load balancer, or Cloudflare in front of a local
  web server) passes requests on.
- **Why:** request limits and the audit log use the client's address. A proxy that is
  not listed counts as one single client, so all shoppers share its limits.
- **How:** list IPs or CIDRs separated by commas and keep the local ones, for example
  `127.0.0.0/8,::1/128,<proxy range>`. Restart `toko-api`. A proxy or tunnel on the
  same machine needs no change, provided it sends `X-Forwarded-For`. The API port
  must not be reachable around the proxy. Set it before the release (OP-01); release 000070 does not know
  the variable, so it changes nothing until then.
- **Verify:** right after the release, sign in, then `GET /api/v1/auth/sessions`: `ipAddress` is your own
  public address. Before the release it is always that of the proxy, also when the setting is right.
- **Roll back:** remove the variable and restart.

## OP-11 Protect the metrics endpoint

- **What:** set `METRICS_TOKEN` in the environment of `toko-api`, and the same token
  in the Prometheus scrape job.
- **Why:** the numbers of `GET /metrics` are meant for the operator only.
- **How:** create it with `openssl rand -hex 32`. Set it in `.env`, and in Prometheus as
  in `deploy/prometheus/scrape.example.yml`. Restart `toko-api` and reload Prometheus. Not
  needed when the proxy already blocks `/metrics`.
- **Verify:** `curl -i https://<api-host>/metrics` answers `401`, and the Prometheus
  target is up.
- **Roll back:** remove the variable and restart.

## OP-12 Check webhook endpoints on private addresses

- **What:** before the release, look for outbound webhook endpoints on the server
  itself or on a private network.
- **Why:** deliveries now go to public addresses only.
- **How:** run
  `psql "$DATABASE_URL" -c "SELECT id, url, active FROM webhook_endpoints"`. If one of
  them is on `localhost` or in a private network and is still needed, set
  `WEBHOOK_ALLOW_PRIVATE_TARGETS=true` for `toko-api` and `toko-worker`.
- **Verify:** after the release, `GET /api/v1/admin/webhook-deliveries` shows no new
  failed delivery with `destination address not allowed`.
- **Roll back:** set the variable to `true` and restart both services.

## OP-13 Decide how long audit logs are kept

- **What:** set `AUDIT_LOG_RETENTION_DAYS` in the environment of `toko-worker`.
- **Why:** audit logs hold addresses and browser names of people. The data protection
  law asks for a period; without the variable they are kept without limit, and every sign-in and
  every change adds one.
- **How:** agree on a period (365 is common for security logs), set the variable,
  restart `toko-worker`, and name the period in the privacy notice. The other points
  that need people are in [DATA_PROTECTION.md](ops/DATA_PROTECTION.md).
- **When:** after OP-02; the job `housekeeping` deletes them once an hour.
- **Verify:** `SELECT min(created_at) FROM audit_logs;` is not older than the period.
- **Roll back:** set it to `0`. Deleted entries come back only from a backup.

## OP-14 Switch on image uploads

- **What:** create a bucket and set the `MEDIA_*` variables for `toko-api` and
  `toko-worker`.
- **Why:** staff can then upload product images and customers can add photos to
  reviews. Without it these uploads answer `503 STORAGE_UNAVAILABLE`.
- **How:**
  1. Create a bucket (Cloudflare R2, AWS S3 or MinIO) that is readable by everybody
     through a domain of your own, and an access key that may only read, write and
     delete objects of this bucket.
  2. Set `MEDIA_S3_ENDPOINT` (for R2 `https://<account>.r2.cloudflarestorage.com`),
     `MEDIA_S3_REGION` (`auto` for R2), `MEDIA_S3_BUCKET`, `MEDIA_S3_ACCESS_KEY_ID`,
     `MEDIA_S3_SECRET_ACCESS_KEY`, `MEDIA_PUBLIC_BASE_URL` (the domain) and
     `MEDIA_STORAGE_ENABLED=true`. The API does not start when one is missing.
  3. Restart both services. The worker deletes the files of deleted images, so it
     needs the same variables and OP-02.
  4. The storefront releases WEB-30 and allows the domain in its `next.config.mjs`.
- **Verify:** upload an image to a product; its `url` opens in a browser.
- **Roll back:** set `MEDIA_STORAGE_ENABLED=false`. Stored images stay visible.

## OP-15 Prepare the host for the release check

- **What:** `APP_ENV=production`, `curl` or `wget` on the host, and at least 45 seconds of stop time for both services.
  Optional: `DEPLOY_HEALTH_PORT` and `DEPLOY_KNOWN_HOSTS` as variables of the GitHub environment
  `production`.
- **Why:** the deploy now checks `/health/ready` and puts the previous programs back when the check
  fails. A wrong port would roll back a good release.
- **How:** on the host.

  `grep '^APP_ENV=' /opt/toko-api/.env` must show `production`. Without it the server runs with the settings for
  development, which accept courier callbacks without a secret, webhooks to private addresses and the
  sample accounts. **If the line is missing or different, do not just add it.** The value also switches on
  checks at the start, in the running release too, and a server that fails one does not start. Try it first
  next to the running service, as the user of the service. This one has a port of its own and ends after 20
  seconds:

  ```sh
  cd /opt/toko-api && APP_ENV=production PORT=18099 timeout 20 ./bin/api; echo "exit $?"
  ```

  `exit 124` means that it ran. Otherwise `panic: production ...` names the setting that is missing: add it to
  `.env` and try again. Only then set `APP_ENV=production`, restart both services at a quiet time, and check
  `systemctl is-active toko-api toko-worker`. If one does not start, take the line out again and restart.
  With `production`, callbacks of couriers are accepted only with `SHIPPING_WEBHOOK_SECRET`: if a courier sends
  any, agree on the secret with it first.

  ```sh
  command -v curl wget
  systemctl show -p TimeoutStopUSec toko-api toko-worker   # 1min 30s is the default and enough
  grep '^PORT=' /opt/toko-api/.env; sudo ss -ltnp | grep api
  ```

  If the service listens on another port than `PORT` (8080 without it), set `DEPLOY_HEALTH_PORT`. If
  the stop time is shorter, set `TimeoutStopSec=60` with `sudo systemctl edit toko-api` (and
  `toko-worker`). For the host key, run `ssh-keyscan -p <port> <host>`, compare it with
  `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the host, and store the output of the first
  command in `DEPLOY_KNOWN_HOSTS`.
- **Verify:** `curl -fsS http://127.0.0.1:<port>/health/ready` answers on the host, and the log of the
  next deploy ends with `Released`.
- **Roll back:** delete the variables.

## OP-16 Back up the database every night

- **What:** a timer for `scripts/ops/backup.sh`, an encrypted copy in another account, and a restore
  drill. For OP-01 one backup by hand is enough.
- **Why:** without a backup a lost database cannot be recovered.
- **How:** copy the scripts to the host (see the top of this page). One backup by hand:
  `BACKUP_DIR=$HOME/toko-backup /opt/toko-api/ops/backup.sh`. The timer and the encrypted copy are in
  [Backup](ops/DISASTER_RECOVERY.md#backup).
- **Verify:** the script ends with `backup of <database>: ...: N tables, N rows, N bytes`, and
  [restoring it](ops/DISASTER_RECOVERY.md#restore-drill) into an empty database ends with
  `restored N tables`. Write down the date and the duration.
- **Roll back:** `sudo systemctl disable --now toko-backup.timer`.

## OP-17 Recover to a point in time

- **What:** archive the write-ahead log with pgBackRest or WAL-G, or use the option of
  the database provider.
- **Why:** a nightly backup can lose a day of orders; this cuts it to about five minutes.
- **How:** [WAL archiving](ops/DISASTER_RECOVERY.md#wal-archiving). `archive_mode` needs a restart of PostgreSQL, so
  the shop is away for some seconds: choose a quiet time. A failing archive fills the disk; set up the alerts named there first.
- **Verify:** `last_archived_time` in `pg_stat_archiver` is younger than 15 minutes after an order or another change, and
  a test recovery works.
- **Roll back:** `archive_mode = off` and a restart of Postgres.

## OP-18 Collect the metrics and load the alerts

- **What:** a Prometheus that scrapes the API and the worker, the rules in
  `deploy/prometheus/alerts*.yml` (not `alerts_test.yml`), and the dashboards in
  `deploy/grafana/dashboards`.
- **Why:** a stopped job keeps stock reserved, and a payment that must be refunded waits, without
  anybody noticing.
- **How:** take the scrape jobs from `deploy/prometheus/scrape.example.yml`. Keep `honor_labels: true`:
  the job alerts do not work without it. Send `severity: critical` to a phone. Import the dashboards
  in Grafana. The worker listens on `127.0.0.1:8081`; if the port is taken, set `WORKER_METRICS_ADDR`
  and restart `toko-worker`.
- **Verify:** in Prometheus, `count by (job) (worker_job_interval_seconds)` lists `checkout_expiry`,
  `outbox_relay` and `product_alerts`, and the alert `ProcessMissing` is not active.
- **Roll back:** remove the scrape jobs. `WORKER_METRICS_ADDR=off` closes the worker's port.

## OP-19 Send webhook deliveries again that stayed failed

- **What:** replay outbound deliveries with the status `FAILED`.
- **Why:** deliveries that failed before this release are not repeated by themselves.
- **How:** as a user with the global role `admin`:
  `GET /api/v1/admin/webhook-deliveries?status=FAILED`, then
  `POST /api/v1/admin/webhook-deliveries/{id}/replay` for those from before the release that are still useful. A
  receiver may get an event twice.
- **Verify:** their status becomes `DELIVERED`.
- **Roll back:** not possible once sent.

## OP-20 Keep queued work in Redis

- **What:** `appendonly yes` and `maxmemory-policy noeviction` in Redis.
- **Why:** Redis holds queued mail and webhooks. Other settings may lose them.
- **How:** change the running Redis, then store it. Do **not** put `appendonly yes` into the file and
  restart: Redis then starts from an empty log and the queue is gone.

  ```sh
  redis-cli config get appendonly; redis-cli config get maxmemory-policy   # note the old values
  redis-cli config set appendonly yes
  redis-cli config set maxmemory-policy noeviction
  redis-cli config rewrite
  ```

  If `config rewrite` fails, Redis may not write its file: add both lines to `redis.conf` by hand, after
  the commands above.
- **Verify:** `redis-cli info persistence | grep -E 'aof_enabled|aof_last_bgrewrite_status'` prints `1` and
  `ok`, and `redis-cli config get maxmemory-policy` prints `noeviction`.
- **Roll back:** the same commands with the old values.

## OP-21 Switch on the newsletter confirmation

- **What:** set `API_PUBLIC_BASE_URL` and then `NEWSLETTER_DOUBLE_OPT_IN=true` in the
  environment of `toko-api`.
- **Why:** new subscribers then confirm their address, so nobody can sign up somebody
  else. `API_PUBLIC_BASE_URL` gives newsletter mail the unsubscribe button that mail
  programs show; large mail providers expect it.
- **When:** `API_PUBLIC_BASE_URL` at any time after the release. The flag after the
  storefront has released the pages `/newsletter/confirm` and `/newsletter/unsubscribe`
  (WEB-36). The flag also puts links to these pages into newsletter mail.
- **How:**
  1. Set `API_PUBLIC_BASE_URL=https://<api-host>`, without `/api/v1`. The API must be
     reachable there from the internet.
  2. Check at the mail provider that the domain signs its mail with DKIM. Mail programs
     show the button only for signed mail.
  3. Set `NEWSLETTER_DOUBLE_OPT_IN=true` and run `sudo systemctl restart toko-api`.
- **Verify:** subscribe with an address of your own. The answer has
  `"status": "PENDING"`, the link in the mail confirms the address, and the original text
  of the welcome mail has a `List-Unsubscribe-Post` header.
- **Roll back:** set the flag to `false` and restart. Links that were already sent keep
  working, and addresses waiting for their confirmation can still confirm.

## OP-22 Switch on live order status and support chat

- **What:** `ORDER_EVENTS_ENABLED=true` and `SUPPORT_CHAT_ENABLED=true` in the environment
  of `toko-api`.
- **Why:** order pages and tickets then update without reloading. Until then the storefront
  asks again from time to time.
- **When:** after the storefront has released WEB-40 and WEB-41.
- **How:**
  1. The reverse proxy must not buffer these answers and must keep them open for more than
     20 seconds without data. For nginx: `proxy_read_timeout 60s` for the API; buffering is
     switched off by the API's `X-Accel-Buffering` header.
  2. Set the variables and run `sudo systemctl restart toko-api`.
  3. Every open page uses one connection. The API allows a quarter of `HTTP_MAX_INFLIGHT`
     (400) per process, so 100 streams, 5 per account and 25 per address (an office, or a mobile network). The storefront falls back when
     there is no room.
- **Verify:** `curl -N -H "Authorization: Bearer <token>" https://<api-host>/api/v1/orders/<id>/events`
  for an order that is under way prints `event: order.snapshot` at once and a comment every 20 seconds. In Prometheus,
  `toko_event_streams_open` shows the streams and `toko_event_streams_refused_total` stays
  at 0.
- **Roll back:** set the variables to `false` and restart.

## OP-23 Switch on cart reminders

- **What:** `CART_REMINDERS_ENABLED=true` in the environment of `toko-api` and
  `toko-worker`. Optional: `CART_REMINDER_AFTER_HOURS` (4) and `MARKETING_MAX_PER_WEEK` (3).
- **Why:** customers who choose it in their privacy settings are reminded of a cart they
  left.
- **When:** after the storefront has released WEB-44, and with `WORKER_JOBS_ENABLED=true`
  (OP-02).
- **How:** set the variable for both services and run
  `sudo systemctl restart toko-api toko-worker`.
- **Verify:** switch reminders on for an account of your own, leave something in the cart,
  and wait for `CART_REMINDER_AFTER_HOURS`. The notification and the email arrive once.
  `worker_job_items_total{job="cart_reminders"}` counts them.
- **Roll back:** set the variable to `false` and restart both.

## OP-24 Switch on bundles and quantity prices

- **What:** `BUNDLES_ENABLED=true` and `QUANTITY_PRICING_ENABLED=true` in the environment
  of `toko-api`.
- **Why:** staff can then sell several products for one price, and larger quantities for
  less.
- **When:** after the storefront has released WEB-46, since a shopper has to see these
  prices before paying.
- **How:** set the variables and run `sudo systemctl restart toko-api`. Then create the
  bundles in the admin.
- **Verify:** `GET /api/v1/storefront/config` shows the features as `true`. A test bundle
  in a cart shows `pricing.bundleDiscount`, and the draft has the same total.
- **Roll back:** set the variables to `false` and restart. Carts return to normal prices
  and shoppers are told once. Orders keep what they paid.

## OP-25 Switch on the loyalty program and referrals

- **What:** `LOYALTY_PROGRAM_ENABLED=true`, and later `REFERRALS_ENABLED=true`, in the
  environment of `toko-api` and `toko-worker`. Set `LOYALTY_PROGRAM_STORES` (tenant ids) if
  the program is not for the default store.
- **Why:** customers then earn points for delivered orders, and for friends they bring.
- **When:** after the storefront has released WEB-45, and with `WORKER_JOBS_ENABLED=true`
  (OP-02). Name only stores you run yourself: a customer has one balance in all stores
  until OP-08 is decided.
- **How:** set the variables and run `sudo systemctl restart toko-api toko-worker`. Then the
  store saves its rules with `PUT /api/v1/admin/loyalty/program`. Orders delivered before
  that earn nothing. Make `referral.holdDays` longer than the time customers have to send
  goods back.
- **Verify:** `GET /api/v1/loyalty/program` answers `enabled: true`. After a delivery
  `worker_job_items_total{job="loyalty",action="orders_credited"}` grows and the customer sees
  the points.
- **Roll back:** for one store, `PUT` the program with `enabled: false`; refunds still take
  points back. For all, set the flag to `false` and restart both. Points already given stay.

## OP-26 Switch on the new recommendations

- **What:** `RECOMMENDATIONS_V2_ENABLED=true` in the environment of `toko-api` and
  `toko-worker`.
- **Why:** the lists then come from what is really bought and looked at together.
- **When:** after the storefront has released WEB-42 and chooses the section title from
  `reason`; otherwise popular products appear under "bought together". It needs
  `WORKER_JOBS_ENABLED=true` (OP-02): the worker counts the pairs and deletes old views.
- **How:** set the variable for both services and run
  `sudo systemctl restart toko-api toko-worker`.
- **Verify:** `worker_job_items_total{job="recommendation_pairs"}` grows within an hour, and
  `GET /api/v1/recommendations/trending` answers with `reason`.
- **Roll back:** set the variable to `false` and restart both. The old "bought together"
  list reads the counted pairs too; `DELETE FROM order_product_pairs;` empties it.

## OP-27 Switch on feature flags and experiments

- **What:** `EXPERIMENTS_ENABLED=true` in the environment of `toko-api`.
- **Why:** staff can show a change to a part of the visitors first and compare variants.
- **When:** after the storefront has released WEB-43.
- **How:** set the variable and run `sudo systemctl restart toko-api`.
- **Verify:** `GET /api/v1/features` answers `200`, and an owner can
  `PUT /api/v1/admin/features/test` with `{"enabled": true, "rolloutBps": 10000}`. Switch the test
  flag off again with `"enabled": false`.
- **Roll back:** set it to `false` and restart. Flags, experiments and counts stay; the
  storefront shows its defaults.

## OP-28 Set the request limits for the real traffic

- **What:** `RATE_LIMIT_EXEMPT_ADDRESSES` for `toko-api`, and no `RATE_LIMIT_GLOBAL_MAX` below 12000 in
  `/opt/toko-api/.env`. Remove `RATE_LIMIT_IP_MAX`, `RATE_LIMIT_USER_MAX` and `RATE_LIMIT_LOGIN_MAX` when they are there:
  release 000070 took all visitors behind the proxy for one address, so they may have been raised for that reason.
  A page of a product takes about 15 requests, and shoppers of a mobile network or an office share one address: when
  many of them get `429` (see Verify), set `RATE_LIMIT_IP_MAX` and `RATE_LIMIT_USER_MAX` to 600.
- **Why:** the server of the storefront renders product pages with requests from its one address and
  without a token. At more than about 60 product pages a minute they come without title and
  description, because one guest address may send 120 requests a minute. `RATE_LIMIT_GLOBAL_MAX` (12000
  a minute by default) counts all guests together; an old, lower value refuses customers in a busy hour.
  Some limits count all accounts of one address in a day (`RATE_LIMIT_ORDER_ADDRESS_MAX`, `RATE_LIMIT_PROOF_ADDRESS_MAX`,
  `RATE_LIMIT_COURIER_ADDRESS_MAX`): raise them for the days of a big sale, since customers of a mobile network share
  addresses, and check that the RajaOngkir plan allows more calls a day than 600.
- **How:** when the storefront's server calls the API over the internet, set
  `RATE_LIMIT_EXEMPT_ADDRESSES=<its addresses>`, separated by commas. Only addresses that you alone use: whoever
  shares one has no limit as a guest. Do not raise the limits per address for everybody instead; they keep a
  single visitor from using up the server. Then `sudo systemctl restart toko-api`. OP-10 has to be right, or
  all visitors have one address.
  Limits do not stop an attack from many addresses; that needs a proxy or CDN in front.
- **Verify:** `sum(increase(toko_http_requests_total{status="429"}[1d]))` stays close to 0.
- **Roll back:** remove the variable and restart.

## OP-29 Decide where traces go

- **What:** `OBS_ENABLE_TRACING=false` for `toko-api`, or `OBS_OTLP_ENDPOINT` with the address of an
  OpenTelemetry collector, with its path: `http://127.0.0.1:4318/v1/traces`.
- **Why:** traces are on by default. Without a collector the API logs `traces export: ... connection
  refused` every few seconds.
- **How:** set one of the variables and run `sudo systemctl restart toko-api`.
- **Verify:** `journalctl -u toko-api --since '10 min ago' -o cat | grep -c 'traces export'` prints `0`.
- **Roll back:** remove the variable and restart.

## OP-30 Use accounts of your own

- **What:** staff accounts with addresses of your own, and none of the sample data.
- **Why:** migration 000026 creates accounts for development, two of them with the role `admin`. They are for
  development only: with `APP_ENV=production` or `staging` the new release does not let them sign in.
  Whether that is set, and how to set it without a failure, is in OP-15.
- **How:** before the release:
  1. Register in the shop with your own address, and confirm it.
  2. On the host ([DATABASE_URL](ops/RUNBOOK.md#the-host)):
     ```sql
     UPDATE users SET roles = '{customer,admin}', email_verified_at = COALESCE(email_verified_at, now()) WHERE email = '<your address>';
     INSERT INTO tenant_memberships (tenant_id, user_id, role, status)
     SELECT t.id, u.id, 'OWNER', 'ACTIVE' FROM tenants t, users u WHERE t.slug = 'default' AND u.email = '<your address>'
     ON CONFLICT (tenant_id, user_id) DO UPDATE SET role = 'OWNER', status = 'ACTIVE';
     ```
  3. Sign in with it and open the admin area.
  4. Take the rights from the sample accounts:
     ```sql
     BEGIN;
     CREATE TEMP TABLE sample AS SELECT id FROM users WHERE password_hash LIKE '%+mDMDRHMbSFiWfl2PbBX7g$%';
     DELETE FROM sessions WHERE user_id IN (SELECT id FROM sample);
     UPDATE tenant_memberships SET role = 'CUSTOMER' WHERE user_id IN (SELECT id FROM sample);
     UPDATE users SET roles = '{customer}', password_hash = '!' WHERE id IN (SELECT id FROM sample);
     COMMIT;
     ```
- **Verify:** `SELECT email, roles FROM users WHERE password_hash LIKE '%+mDMDRHMbSFiWfl2PbBX7g$%';` returns
  nothing, and `SELECT u.email, m.role FROM tenant_memberships m JOIN users u ON u.id = m.user_id WHERE m.role <> 'CUSTOMER';`
  lists only people you know. Check the audit log for actions of the sample accounts.
- **Roll back:** not needed; the accounts stay as customers.

## OP-31 Show staff how to confirm a transfer

- **What:** a way for staff to confirm bank transfers and to record their refunds until the storefront has
  the two dialogs (WEB-48 in the [handoff](WEB_HANDOFF.md)).
- **Why:** staff are told now when a customer uploads a transfer proof, but the admin area has no button to
  confirm the payment, and its refund button works for payments of the provider only. An order with a proof
  expires after three days.
- **How:** in `bash`, with the account of an owner, administrator or manager:
  ```bash
  api=https://<address of the API>; store=<id of the store>
  read -r -p 'Email: ' email; read -r -s -p 'Password: ' password; echo
  token=$(jq -n --arg e "$email" --arg p "$password" '{email: $e, password: $p}' |
    curl -sf "$api/api/v1/auth/login" -H "X-Tenant-ID: $store" -H 'Authorization: Bearer none' -H 'Content-Type: application/json' -d @- | jq -r .data.accessToken)
  staff() { curl -s -X "$1" "$api/api/v1/admin/$2" -H "X-Tenant-ID: $store" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' "${@:3}"; }

  staff GET "orders?search=<order number>" | jq '.data[] | {id, status, total}'
  staff GET "orders/<id>/payment-proofs" | jq .                          # then compare with the bank statement
  staff GET "orders/<id>/payment-proofs/<proofId>" -o proof              # the file
  staff POST "orders/<id>/confirm-payment" -d '{"note": "<reference of the bank>"}'
  staff POST "returns/<returnId>/refund" -d '{"method": "manual"}'       # after the money was sent back
  staff PATCH "orders/<id>/status" -d '{"status": "CANCELLED"}'          # a packed order whose payment was taken back or refunded
  ```
- **Verify:** the order is `PAID` in the admin area.
- **Roll back:** nothing to roll back. After a payment that was confirmed by mistake, cancel the order with the last
  command and close the payment in the list of refunds (`mark-refunded`).
