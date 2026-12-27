# Operator to-do

Steps that need a person: credentials, provider accounts, production queries and
environment variables. Highest priority first. Each entry says what, why, how, how
to verify and how to roll back.

## OP-01 Release the delivery branch

- **What:** merge `claude/relaxed-sagan-21181s` from `sales-leadgeeks/toko-api` into
  `main` of `noah-isme/toko-api`.
- **Why:** the session that did the work can push only to the fork. A push to
  `main` of `noah-isme/toko-api` is what deploys to production.
- **How:** read the other entries first. OP-03, OP-12 and OP-15 must be done before the
  merge.
  Then open a pull request from the fork's branch, wait for CI, and merge it.
- **Verify:** the "Deploy Production" run is green and
  `curl -fsS https://<api-host>/health/ready` answers `200`.
- **Afterwards:** change the released entries in `docs/WEB_HANDOFF.md` from
  `planned` to `live`.
- **Roll back:** `git revert -m 1 <merge-commit>` and push. Migrations only add to
  the schema, so the previous binaries keep working with it.

## OP-02 Keep periodic jobs switched on

- **What:** set `WORKER_JOBS_ENABLED=true` in the environment of `toko-worker`.
- **Why:** the periodic jobs end unpaid orders. Without them the stock of unpaid
  orders stays reserved.
- **How:** add the variable to the service's environment file, then run
  `sudo systemctl restart toko-worker`.
- **Verify:** `journalctl -u toko-worker | grep periodic-jobs` shows
  `component started`.
- **Roll back:** set it to `false` and restart the worker.

## OP-03 Set the Xendit callback token before the release

- **What:** set `XENDIT_CALLBACK_TOKEN` in the environment of `toko-api` **before** the
  release is deployed, if `PAYMENT_PROVIDER=xendit` or if Xendit invoices created earlier
  can still be paid. Nothing to do when Xendit was never used.
- **Why:** Xendit callbacks are accepted only with this token. With
  `PAYMENT_PROVIDER=xendit` and no token the API refuses to start, so the deploy fails
  after the binaries were replaced.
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
  `psql "$DATABASE_URL" -f docs/ops/reports/voucher_usage_drift.sql`. If it lists
  vouchers, review them, then run in one transaction:

  ```sql
  BEGIN;
  SET LOCAL lock_timeout = '5s';
  CREATE TABLE IF NOT EXISTS voucher_used_count_backup AS
    SELECT id, used_count, now() AS saved_at FROM vouchers;
  UPDATE vouchers v
  SET used_count = (SELECT count(*) FROM voucher_usages vu
                    WHERE vu.voucher_id = v.id AND vu.status IN ('RESERVED', 'USED'));
  COMMIT;
  ```

- **Verify:** the report lists nothing.
- **Roll back:** `UPDATE vouchers v SET used_count = b.used_count FROM
  voucher_used_count_backup b WHERE b.id = v.id;`

## OP-05 Reserve vouchers at checkout

- **What:** set `VOUCHER_RESERVE_AT_CHECKOUT=true` for `toko-api`.
- **Why:** a voucher use is then counted when the order is created, so limits also
  hold for orders that wait for payment.
- **When:** after the release that contains it runs on both `toko-api` and
  `toko-worker`, periodic jobs are on (OP-02), and the report of OP-04 is empty.
- **How:** add the variable to the service's environment file, then run
  `sudo systemctl restart toko-api`.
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
  `toko_checkout_without_idempotency_key_total` has not grown for a week.
- **How:** add the variable to the service's environment file, then run
  `sudo systemctl restart toko-api`.
- **Verify:** place an order in the storefront. A request without the header answers
  `400 IDEMPOTENCY_KEY_REQUIRED`.
- **Roll back:** set it to `false` and restart.

## OP-07 Validate the loyalty balance constraint

- **What:** validate `loyalty_profiles_points_nonnegative`.
- **Why:** the constraint already checks every new write. Validating it confirms the
  rows that existed before.
- **How:** check first, read only:
  `SELECT user_id, points FROM loyalty_profiles WHERE points < 0;`
  If it returns rows, decide with the store owner how to correct them and add a
  ledger row of type `adjusted` for each. When it returns none:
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
  `psql "$DATABASE_URL" -f docs/ops/reports/loyalty_per_tenant_impact.sql`, then
  choose one of the options in the ADR and record the choice there.
- **Verify:** the ADR names the chosen option and its date. The migration can then be
  written and tested.
- **Roll back:** nothing changes until the migration is released.

## OP-09 Allow two-factor sign-in for staff

- **What:** set `TWO_FACTOR_ENCRYPTION_KEY` and `STAFF_2FA_ENABLED=true` in the
  environment of `toko-api`.
- **Why:** staff can then protect their account with an authenticator app. The key
  encrypts the secrets in the database. It is off until the storefront has the
  screens (WEB-20).
- **How:** create the key once with `openssl rand -base64 32` and keep a copy in the
  password manager. Set both variables, then `sudo systemctl restart toko-api`. The
  API does not start with a wrong key.
- **Verify:** `GET /api/v1/auth/2fa` as a staff member answers `"available": true`.
- **Roll back:** set `STAFF_2FA_ENABLED=false`. Accounts that already use it keep
  needing a code, so keep the key. A changed key locks these accounts: see
  "Two-factor sign-in" in the [runbook](ops/RUNBOOK.md).

## OP-10 Name the proxies in front of the API

- **What:** set `TRUSTED_PROXIES` in the environment of `toko-api` when a proxy that
  is not on the same machine (a load balancer, or Cloudflare in front of a local
  web server) passes requests on.
- **Why:** request limits and the audit log use the client's address. A proxy that is
  not listed counts as one single client, so all shoppers share its limits.
- **How:** list IPs or CIDRs separated by commas and keep the local ones, for example
  `127.0.0.0/8,::1/128,<proxy range>`. Restart `toko-api`. A proxy or tunnel on the
  same machine needs no change, provided it sends `X-Forwarded-For`. The API port
  must not be reachable around the proxy.
- **Verify:** sign in, then `GET /api/v1/auth/sessions`: `ipAddress` is your own
  public address.
- **Roll back:** remove the variable and restart.

## OP-11 Protect the metrics endpoint

- **What:** set `METRICS_TOKEN` in the environment of `toko-api`, and the same token
  as `authorization.credentials` in the Prometheus scrape job.
- **Why:** `GET /metrics` shows operational numbers to anybody who can reach the API.
- **How:** `openssl rand -hex 32`, set it in both places, restart `toko-api`, reload
  Prometheus. Not needed when the proxy already blocks `/metrics`.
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
  law asks for a period; without the variable they are kept without limit.
- **How:** agree on a period (365 is common for security logs), set the variable,
  restart `toko-worker`, and name the period in the privacy notice. The other points
  that need people are in [DATA_PROTECTION.md](ops/DATA_PROTECTION.md).
- **Verify:** the worker logs `job run` for `housekeeping` with `audit_logs_deleted`.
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
  4. Allow the domain in the storefront's `next.config.mjs` (WEB-30).
- **Verify:** upload an image to a product; its `url` opens in a browser.
- **Roll back:** set `MEDIA_STORAGE_ENABLED=false`. Stored images stay visible.

## OP-15 Prepare the host for the release check

- **What:** have `curl` or `wget` on the host and `TimeoutStopSec` of at least 45 in both
  systemd units. Optional: `DEPLOY_HEALTH_PORT` and `DEPLOY_KNOWN_HOSTS` as variables of
  the GitHub environment `production`.
- **Why:** the deploy now checks `/health/ready` and puts the previous binaries back
  when the check fails. A wrong port would roll back a good release. Do this before the
  first release (OP-01).
- **How:** compare `PORT` in `/opt/toko-api/.env` with `ss -ltnp` and set
  `DEPLOY_HEALTH_PORT` if they differ. For the host key, run
  `ssh-keyscan -p <port> <host>`, compare it with
  `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` on the host, and store it in
  `DEPLOY_KNOWN_HOSTS`.
- **Verify:** `curl -fsS http://127.0.0.1:<port>/health/ready` answers on the host, and
  the deploy log ends with `Released`.
- **Roll back:** delete the variables.

## OP-16 Back up the database every night

- **What:** a timer for `scripts/ops/backup.sh`, an encrypted copy in another account,
  and a restore drill.
- **Why:** without a backup a lost database cannot be recovered.
- **How:** follow "Backup" in [DISASTER_RECOVERY.md](ops/DISASTER_RECOVERY.md). The
  deploy uploads only binaries, so copy `scripts/ops/` to the host.
- **Verify:** `scripts/ops/restore.sh` into an empty database ends with
  `restored N tables`. Write down the date and the duration.
- **Roll back:** disable the timer.

## OP-17 Recover to a point in time

- **What:** archive the write-ahead log with pgBackRest or WAL-G, or use the option of
  the database provider.
- **Why:** a nightly backup can lose a day of orders; this cuts it to about five minutes.
- **How:** "WAL archiving" in [DISASTER_RECOVERY.md](ops/DISASTER_RECOVERY.md).
- **Verify:** `last_archived_time` in `pg_stat_archiver` is younger than 15 minutes, and
  a test recovery works.
- **Roll back:** `archive_mode = off` and a restart of Postgres.

## OP-18 Collect the worker's metrics and load the alerts

- **What:** scrape `127.0.0.1:8081/metrics` on the host, and load
  `deploy/prometheus/alerts*.yml` (not `alerts_test.yml`) and the dashboards in
  `deploy/grafana`.
- **Why:** a stopped expiry job keeps stock reserved without anybody noticing.
- **How:** add the target to Prometheus. If the port is taken, set
  `WORKER_METRICS_ADDR` and restart `toko-worker`.
- **Verify:** `curl -s 127.0.0.1:8081/metrics | grep worker_job_interval_seconds` lists
  the jobs.
- **Roll back:** `WORKER_METRICS_ADDR=off`.

## OP-19 Send webhook deliveries again that stayed failed

- **What:** replay outbound deliveries with the status `FAILED`.
- **Why:** deliveries that failed before this release are not repeated by themselves.
- **How:** `GET /api/v1/admin/webhook-deliveries?status=FAILED`, then
  `POST /api/v1/admin/webhook-deliveries/{id}/replay` for those that are still useful. A
  receiver may get an event twice.
- **Verify:** their status becomes `DELIVERED`.
- **Roll back:** not possible once sent.

## OP-20 Keep queued work in Redis

- **What:** `appendonly yes` and `maxmemory-policy noeviction` in `redis.conf`.
- **Why:** Redis holds queued emails and webhooks. Other settings may lose them.
- **How:** change the file and restart Redis. The API and the worker connect again.
- **Verify:** `redis-cli config get maxmemory-policy` prints `noeviction`.
- **Roll back:** the old values.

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
     (400) per process, so 100 streams, and 5 per account. The storefront falls back when
     there is no room.
- **Verify:** `curl -N -H "Authorization: Bearer <token>" https://<api-host>/api/v1/orders/<id>/events`
  prints `event: order.snapshot` at once and a comment every 20 seconds. In Prometheus,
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
  list reads the counted pairs too. `DELETE FROM order_product_pairs;` empties it, as it is
  today.

## OP-27 Switch on feature flags and experiments

- **What:** `EXPERIMENTS_ENABLED=true` in the environment of `toko-api`.
- **Why:** staff can show a change to a part of the visitors first and compare variants.
- **When:** after the storefront has released WEB-43.
- **How:** set the variable and run `sudo systemctl restart toko-api`.
- **Verify:** `GET /api/v1/features` answers `200`, and an owner can
  `PUT /api/v1/admin/features/test`.
- **Roll back:** set it to `false` and restart. Flags, experiments and counts stay; the
  storefront shows its defaults.
