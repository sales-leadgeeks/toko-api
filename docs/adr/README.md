# Architecture Decision Records

The decisions that shaped Toko API, and why they were made.

## Index

| # | Title | Status | Date |
|---|-------|--------|------|
| [001](001-monolith-modular-layout.md) | Modular monolith over microservices | Accepted | 2024-01 |
| [002](002-sqlc-codegen.md) | sqlc for data access | Accepted | 2024-01 |
| [003](003-chi-router.md) | go-chi as HTTP router | Accepted | 2024-01 |
| [004](004-jwt-auth.md) | JWT authentication with refresh tokens | Accepted | 2024-02 |
| [005](005-multi-tenancy.md) | Header-based multi-tenancy with membership guard | Accepted | 2024-06 |
| [006](006-payment-provider-interface.md) | Pluggable payment provider interface | Accepted | 2024-03 |
| [007](007-embedded-migrations.md) | Embedded migrations in binary | Accepted | 2024-04 |
| [008](008-redis-task-queue.md) | Redis-based task queue over external broker | Accepted | 2024-05 |
| [009](009-circuit-breaker-resilience.md) | In-process circuit breaker for webhook delivery | Accepted | 2024-05 |
| [010](010-observability-stack.md) | Prometheus + OpenTelemetry + zerolog | Accepted | 2024-03 |
| [011](011-tenant-rbac.md) | Tenant-scoped staff roles and permissions | Accepted | 2026-10 |
| [012](012-loyalty-per-tenant.md) | Loyalty balances per tenant | Proposed | 2026-12 |
| [013](013-transactional-outbox.md) | Domain events are stored in the transaction of their change | Accepted | 2026-12 |
| [014](014-feature-switches.md) | Optional features are switched by environment variables | Accepted | 2026-12 |
| [015](015-live-updates-by-polling.md) | Live updates are server-sent events from a polling watcher | Accepted | 2026-12 |
| [016](016-experiments-by-hash.md) | Flags and experiments assign visitors by hash | Accepted | 2026-12 |
| [017](017-media-in-object-storage.md) | Images are uploaded through the API to S3-compatible storage | Accepted | 2026-12 |

## Format

Each ADR follows this template:

```
# ADR-NNN: Title

**Status:** Proposed | Accepted | Deprecated | Superseded
**Date:** YYYY-MM

## Context
## Decision
## Consequences
## Updates
```

An accepted decision is not rewritten. When a part of it changes, add a dated line to `Updates`. When it is
replaced, write a new ADR and set the old one to `Superseded`.
