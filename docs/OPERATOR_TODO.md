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
