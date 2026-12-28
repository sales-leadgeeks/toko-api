# Disaster recovery

What to back up, how to restore it, and what is lost in between. The scripts are
in `scripts/ops/`; `scripts/ops/backup_test.go` runs both against a populated
database on every change.

## Targets

| Case | RPO (data lost at most) | RTO (time to serve again) |
|---|---|---|
| Bad release | nothing | 2 minutes, automatic (`deploy/release.sh`) |
| Redis lost | see "Redis" below | 15 minutes |
| Database damaged or deleted, nightly dumps only | 24 hours | 1 hour |
| Database damaged or deleted, with WAL archiving | 5 minutes | 2 hours |
| Host lost | as for the database | 4 hours |

A day of lost orders is a day of payments without an order. The dump alone is the
minimum; WAL archiving is what a shop with daily sales needs.

The times are targets. Replace them with measured ones after each restore drill.

## What to keep

| What | Where it lives | How it is kept |
|---|---|---|
| PostgreSQL | database host | nightly dump and WAL archive, below |
| Configuration and secrets | `/opt/toko-api/.env` | a password manager or secret store, not next to the dumps |
| systemd units, reverse proxy, sudo rules | the host | a private infrastructure repository |
| Code, migrations | GitHub | any commit can be built and deployed again |
| Product images, review photos | the bucket `MEDIA_S3_BUCKET` | versioning, or a copy in another account; the database only holds their addresses |
| Redis | the host | not backed up; it can be lost |

Secrets that cannot be recreated without consequences:

- `JWT_SECRET`: with a new value everybody's next request is refused once and signed in again by the refresh cookie, and
  unsubscribe links in newsletter mail that was already sent stop working. To sign everybody out, for example after a
  break-in, also run `DELETE FROM sessions;`.
- `PUSH_VAPID_PUBLIC_KEY` and `PUSH_VAPID_PRIVATE_KEY`: a new pair makes every browser
  subscription useless; customers have to subscribe again.
- `SHIPPING_WEBHOOK_SECRET` and `XENDIT_CALLBACK_TOKEN`: change them here and at the
  courier or provider at the same time.
- `TWO_FACTOR_ENCRYPTION_KEY`: without it no staff member with two-factor sign-in can
  sign in, until their second factor is removed ([runbook](RUNBOOK.md#two-factor-sign-in-and-sessions)).
- Payment, SMTP, storage and courier keys: create new ones in the provider's dashboard.
- `DEPLOY_SSH_KEY` (GitHub): create a new pair and install the public key.

## Backup

```sh
BACKUP_DIR=/var/backups/toko /opt/toko-api/ops/backup.sh
```

`backup.sh` reads `DATABASE_URL`, or takes it from the file `ENV_FILE` (`/opt/toko-api/.env`). It writes
three files per backup:

- `toko-<UTC time>.dump`: `pg_dump` custom format, one consistent snapshot. The shop
  can stay open.
- `toko-<UTC time>.rows`: rows per table, counted in the same snapshot.
- `toko-<UTC time>.sha256`: checksums. It is written last; a set without it is
  incomplete.

It reads the dump back before it reports success, and keeps the newest
`BACKUP_KEEP` (14) sets. Use client tools of the server's major version or newer.

The deploy does not copy the scripts. Copy them once, and again when they change:
`scp -r scripts/ops <user>@<host>:/opt/toko-api/`.

Run the backup every night with a systemd timer, as a user of its own that owns the backup directory.
Put `DATABASE_URL` and `BACKUP_PUBLIC_KEY` (below) into `/etc/toko-backup.env`, readable by root only;
systemd passes them on:

```ini
# /etc/systemd/system/toko-backup.service
[Service]
Type=oneshot
User=toko-backup
EnvironmentFile=/etc/toko-backup.env
Environment=BACKUP_DIR=/var/backups/toko
ExecStart=/opt/toko-api/ops/backup.sh
ExecStartPost=/usr/local/bin/toko-backup-offsite

# /etc/systemd/system/toko-backup.timer
[Timer]
OnCalendar=*-*-* 19:30:00 UTC
Persistent=true

[Install]
WantedBy=timers.target
```

`sudo systemctl enable --now toko-backup.timer` switches it on, `sudo systemctl start toko-backup`
runs it once, and `systemctl list-timers toko-backup.timer` shows the next run.

`toko-backup-offsite` is yours to write: it copies the newest set to storage in
another account and region. The dump holds names, addresses and orders, so
encrypt it before it leaves the host, for example:

```sh
#!/usr/bin/env bash
set -euo pipefail
set=$(ls -1 /var/backups/toko/toko-*.sha256 | tail -n 1)
for file in "${set%.sha256}.dump" "${set%.sha256}.rows" "$set"; do
  age -r "$BACKUP_PUBLIC_KEY" "$file" | rclone rcat "offsite:toko/$(basename "$file").age"
done
```

Keep the private key where the secrets are. Give the storage a retention rule (for
example 14 daily and 12 monthly sets) and write access without the right to delete.
Watch the age of the newest file: a backup that stopped is noticed otherwise on the
day it is needed.

### WAL archiving

A dump goes back to last night. To go back to any minute, archive the write-ahead
log as well. Use a tool made for it, such as pgBackRest or WAL-G; a managed
database has the same as "point-in-time recovery", which only needs to be switched
on. The settings that matter:

- `archive_mode = on`, `archive_command` of the tool, `archive_timeout = 300`: at most
  five minutes are lost.
- A full base backup every week and an incremental one every day.
- An alert when `last_failed_time` in `pg_stat_archiver` is newer than `last_archived_time` (without orders nothing is
  archived, so the age alone says little), and one on the free disk space: while the archive command fails, PostgreSQL keeps
  every log file, until the disk is full and the shop stops.

Keep the nightly dump too. It is independent of the server's version and files,
and a single table can be read from it.

## Restore

Stop both services first (`sudo systemctl stop toko-api toko-worker`), or the shop goes on writing to the
damaged database. Then, into a new, empty database:

```sh
sudo -u postgres createdb -O <user in DATABASE_URL> toko_restored
TARGET_DATABASE_URL=postgres://<user in DATABASE_URL>:.../toko_restored /opt/toko-api/ops/restore.sh toko-<time>.dump
```

The database and the restore belong to the user of the shop. With another user the tables would belong to
that one, and neither the migrations nor the API could use them.

`restore.sh` checks the checksum, refuses a database that has tables, restores in
one transaction, compares the rows of every table with the backup, and prints them
together with the schema version. An error leaves the target as it was.

To replace a damaged database in place, name it:

```sh
sudo systemctl stop toko-api toko-worker
/opt/toko-api/ops/backup.sh                       # keep what is there, damaged or not
TARGET_DATABASE_URL=postgres://.../toko /opt/toko-api/ops/restore.sh --replace=toko toko-<time>.dump
```

`--replace` drops the schema `public`, so the user of the shop has to own it. The better way, when there is room, is a new
database and a changed `DATABASE_URL`: the damaged one stays for the investigation.

For a database of many gigabytes one transaction is slow. Then use
`pg_restore --no-owner --no-privileges --jobs=4 -d <empty database> <file>.dump` after
`sha256sum -c <file>.sha256`, and compare the counts with the `.rows` file.

### After a restore

Do these in order. Steps 4 and 5 are about money. First, when the restored database is a new one, name it in both places:

- `DATABASE_URL` in `/opt/toko-api/.env`. A shell that has the old value already keeps it, and the programs you start
  there would change the old database. So set it again and look:
  ```sh
  cd /opt/toko-api && export DATABASE_URL="$(sed -n 's/^DATABASE_URL=//p' .env | tail -1 | tr -d "\"'")"
  psql "$DATABASE_URL" -c 'SELECT current_database()'   # the restored one
  ```
- `DATABASE_URL` in `/etc/toko-backup.env`, or the nightly backup goes on saving the old database. Then
  `sudo systemctl start toko-backup && journalctl -u toko-backup -o cat | grep '^backup of' | tail -1` names the database.

1. Run the migrations of the release you start: `./bin/migrate up` in `/opt/toko-api`. A dump can
   be older than the programs.
2. Before the API starts, skip the numbers that were given out after the backup. Customers have them on orders and
   invoices, and a transfer that names one must not be booked on another order. With the day of the
   backup (UTC) in place of `2026-12-27`:
   ```sql
   INSERT INTO order_number_counters (day, last_value)
   SELECT day::date, 50000 FROM generate_series('2026-12-27'::date, (now() AT TIME ZONE 'UTC')::date, interval '1 day') AS day
   ON CONFLICT (day) DO UPDATE SET last_value = order_number_counters.last_value + 50000;
   INSERT INTO invoice_counters (tenant_id, last_number) SELECT id, 1000 FROM tenants
   ON CONFLICT (tenant_id) DO UPDATE SET last_number = invoice_counters.last_number + 1000;
   ```
3. Tell staff that nobody packs, sends, cancels or refunds anything until step 5 is done: orders look as they did at
   the time of the backup, and customers would get parcels and money twice. Then set `WORKER_JOBS_ENABLED=false` and
   start the API only. With the jobs on, orders whose payment is missing in the restored data would be expired and
   their stock sold again.
   - **Before the start** take back, with `psql`, what the restore undid for people. The replaced database has the
     changes, if it can still be read:
     - Staff rights that were withdrawn: `SELECT created_at, actor_user_id, method, path FROM audit_logs WHERE path LIKE '/api/v1/admin/%' AND method <> 'GET' AND status < 300 AND created_at > '<time of the backup>' ORDER BY 1;`
       lists everything staff changed; without it ask them. For each in the restored database
       `UPDATE tenant_memberships SET role = 'CUSTOMER', updated_at = now() WHERE user_id = '<id>' AND tenant_id = '<store>';`
       and for a platform administrator `UPDATE users SET roles = array_remove(roles, 'admin') WHERE id = '<id>';`
     - Sessions that were ended: `DELETE FROM sessions;` in the restored database. Everybody signs in again. A password that
       was changed since is the old one: whoever cannot sign in uses "forgot password".
     - Mail that was refused: `SELECT tenant_id, email FROM newsletter_subscribers WHERE unsubscribed_at > '<time of the backup>';`
       and `SELECT DISTINCT ON (user_id) user_id, preferences FROM privacy_preference_changes WHERE changed_at > '<time of the backup>' ORDER BY user_id, changed_at DESC;`
       Repeat both in the restored database, in `newsletter_subscribers` (`status = 'UNSUBSCRIBED'`) and
       `user_privacy_preferences`.
   - **Start it closed:** let only your own address through the proxy. Correct prices, vouchers and sales in the admin area,
     which are those of the backup, then open the proxy. Do not set prices with SQL: the price of a product is also on
     its variants.
4. Bring in the payments made after the time of the backup, all of them before step 8:
   - **At the provider** (Midtrans: Transactions, Xendit: Invoices): send the notification again from the dashboard, or
     confirm the order with `POST /api/v1/admin/orders/{id}/confirm-payment` and `{"method": "gateway"}`. Send the
     notifications of payments that were taken back again, too.
   - **Transfers on the bank statement:** confirm the order with the same request without `method`. Their proofs are
     lost, so nothing here points to them.
   - The order does not exist here: contact the customer, then create the order again or return the money.
5. Bring in what staff did after the time of the backup:
   - **Parcels** in the courier's list: their orders are `PAID` or `PACKED` here again. Record each
     with `POST /api/v1/admin/orders/{id}/shipment` and set its status. The customer gets the mail about it again.
   - **Cancelled orders**, as far as staff remember them or the customer has the mail: cancel them again. One that was
     paid then appears in `GET /api/v1/admin/payments/refund-needed`. If its money was returned already, pay nobody and
     only close it with `POST /api/v1/admin/payments/{id}/mark-refunded`.
   - **Refunds of returns** in the provider's dashboard and on the bank statement: record each on its return with
     `POST /api/v1/admin/returns/{id}/refund` and `{"method": "manual", "amount": <amount>}`, never through the gateway.
     A return that was requested after the backup is gone; the customer has to request it again first.
   - **Stock** of products that were sold: compare it with reality.

   Now staff can go on.
6. Delete again the accounts that were deleted after the backup. The audit log of the replaced
   database lists them, if it can still be read:
   `SELECT DISTINCT actor_user_id FROM audit_logs WHERE method = 'DELETE' AND path = '/api/v1/users/me' AND status = 204 AND created_at > '<time of the backup>';`
   For each: `cd /opt/toko-api && ./bin/worker forget-account <id>`. It names the database, and says when an order or a return has to be
   finished first. **Never** delete from `users` yourself: refunds would go with the account, and addresses would stay.
7. Empty the caches: `redis-cli --scan --pattern 'cache:*' | xargs -r redis-cli del`.
   Leave the queue; tasks of events that no longer exist are dropped with a log line.
8. Switch the jobs and the worker on again.

## Redis

Redis holds nothing that must be restored. When its data is lost:

| Data | Effect |
|---|---|
| Queue (`q:*`) | Emails, pushes and webhook deliveries that were queued are gone. The outbox relay queues again what was not dispatched. For events that were dispatched but not delivered: `UPDATE domain_events SET dispatched_at = NULL, dispatch_attempts = 0 WHERE (topic LIKE 'order.%' OR topic LIKE 'payment.%' OR topic LIKE 'shipment.%' OR topic LIKE 'return.%') AND occurred_at > '<time of the loss minus an hour>';` within `OUTBOX_RELAY_MAX_AGE_SEC` (24 h). Customers may get such an email twice. Webhook deliveries that stay `PENDING` or `FAILED` can be sent with `POST /api/v1/admin/webhook-deliveries/{id}/replay`. |
| Dead letters | Kept: they are in PostgreSQL (`queue_dlq`). |
| Idempotency keys, replay markers | A request or callback repeated within 10 minutes is handled again. Checkout is not affected: it keeps its key on the order. Payment callbacks are safe to repeat. |
| Rate limits, caches, locks | Rebuilt by themselves. |

Persistence is still worth having, because it saves the queue: `appendonly yes`, with
`maxmemory-policy noeviction`, since any other policy may evict queued tasks. OP-20 in
[OPERATOR_TODO.md](../OPERATOR_TODO.md) has the commands; do not switch it on by a restart.

What the API does while Redis is away is in the [runbook](RUNBOOK.md#redis-outage).

## Host lost

1. Create a host with PostgreSQL 16, Redis 7, the systemd units, the sudo rules of the deploy user
   and the proxy, and the database user of the shop:
   `sudo -u postgres createuser --pwprompt <user in DATABASE_URL>`.
2. Create `/opt/toko-api/bin` and `/opt/toko-api/.env` (from the secret store) for the
   deploy user. **Set `WORKER_JOBS_ENABLED=false` in it**, unless the database survived: the
   deploy in step 4 starts the worker, which would otherwise expire orders that were paid after the
   backup. Step 8 of "After a restore" switches the jobs on again.
3. Copy the scripts (`scp -r scripts/ops <user>@<host>:/opt/toko-api/`), fetch the newest set from the off-site storage,
   decrypt each file (`age -d -i <private key> -o <file> <file>.age`) and [restore](#restore) it. Then put the restored database into
   `DATABASE_URL` of `.env`, **before the next step**: with another one the release would open an empty shop. Or put the
   database there that survived.
   Set up the timer of the nightly backup again.
4. Set `DEPLOY_HOST`, `DEPLOY_USER` and `DEPLOY_PORT` (and `DEPLOY_KNOWN_HOSTS`, when it is
   used) in the GitHub environment `production` and run "Deploy Production" again. GitHub can repeat
   a run for 30 days; later push an empty commit to `main`:
   `git commit --allow-empty -m "chore: deploy to the new host"`.
5. After a restore: steps 1 to 3 of "After a restore", so that no new order gets a number that a customer has.
6. Move the DNS records. Payment providers and couriers call the public name, so
   nothing changes for them.
7. Continue with step 4 of "After a restore".

## Restore drill

Every three months, and after a change of the PostgreSQL major version. It touches
nothing in production.

1. Fetch the newest set from the off-site storage and decrypt it on a machine that is
   not the production host.
2. `sudo -u postgres createdb -O <user> toko_drill`, then run `restore.sh` into it as that user. It must end with
   `restored N tables`.
3. Start the API of the same release against it, without the worker, with its own Redis and without
   any real key, so that no provider and no customer notices: `APP_ENV=staging`,
   `JWT_SECRET` with a new random value (`openssl rand -hex 32`), `PAYMENT_PROVIDER=stub`,
   `SHIPPING_PROVIDER=rajaongkir-mock`, `NOTIFY_EMAIL_ENABLED=false`, no `SMTP_HOST`. `/health/ready` answers 200, a product page and an old order can be read.
4. With WAL archiving: recover to a time you choose, and check that the last order
   before it is there.
5. Drop the database and delete the files: they hold customer data.
6. Write down the date, the size and the times, and correct the targets above.

| Date | Backup | Size | Restore took | Result |
|---|---|---|---|---|
| | | | | no drill on production data yet |
