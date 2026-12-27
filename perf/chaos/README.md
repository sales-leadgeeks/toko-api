# When a dependency fails

What to try by hand on a development machine, and what should happen. `TestRedisOutage` in `internal/app` checks
the Redis case on every change.

| Case | How | Expected |
|---|---|---|
| Database away | `docker-compose stop db` | `/health/ready` answers `503`. Product lists that are in the cache are still served, everything else answers `500`. It recovers after `docker-compose start db`. |
| Redis away | `docker-compose stop redis` | `/health/ready` answers `200` with `"redis":"unavailable"`. The shop works without cache and limits; see [Redis outage](../../docs/ops/RUNBOOK.md#redis-outage). |
| Provider away | `perf/chaos/provider_down.sh <host>` blocks a host with `iptables` until it is stopped (needs `sudo`) | After some calls `breaker_state` of the provider is 1. Orders are still created, without a payment link; see [Payment provider outage](../../docs/ops/RUNBOOK.md#payment-provider-outage). |

`db_down.sh` and `redis_down.sh` only print a line.
