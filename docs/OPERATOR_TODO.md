# Operator to-do

Steps that need a person: credentials, provider accounts, production queries and
environment variables. Highest priority first. Each entry says what, why, how, how
to verify and how to roll back.

## OP-01 Release the delivery branch

- **What:** merge `claude/relaxed-sagan-21181s` from `sales-leadgeeks/toko-api` into
  `main` of `noah-isme/toko-api`.
- **Why:** the session that did the work can push only to the fork. A push to
  `main` of `noah-isme/toko-api` is what deploys to production.
- **How:** read the other entries first, since some must be done before the merge.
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
