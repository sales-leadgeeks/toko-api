# Repository Guidelines

## Project Structure & Module Organization
- `cmd/api`, `cmd/worker`, `cmd/tools/*`: entrypoints for the HTTP API, background worker, and maintenance tools.
- `internal/*`: application modules (handlers, services, middleware, and shared utilities).
- `internal/db/queries`: SQL sources for sqlc; `internal/db/gen`: generated Go code (do not edit by hand).
- `migrations/`: database schema migrations, ordered by prefix.
- `docs/`: API contracts, ops docs, and frontend integration guidance.
- `deploy/`: Kubernetes, Prometheus, and Grafana assets; `perf/`: load/chaos tooling and k6 scripts.
- `openapi.yaml` and `openapi/`: OpenAPI spec and snippets.

## Build, Test, and Development Commands
- `docker-compose up -d`: start local dependencies (Postgres, Redis, etc.).
- `make dev`: run the API with live reload via Air.
- `air`: run the same live-reload loop directly.
- `go build ./cmd/api`: build the API binary locally.
- `make test`: run all Go tests with race detection and coverage.
- `make lint`: run `golangci-lint` on the codebase.
- `make migrate-up`: apply DB migrations using `DATABASE_URL`.
- `make sqlc`: regenerate sqlc output after editing `internal/db/queries`.
- `./verify_all.sh`: smoke-test key HTTP flows against a running API.
- `deploy/release.sh`: runs on the production host during a deploy; `go test ./deploy` tests it with stub binaries.
- `scripts/ops/backup.sh`, `scripts/ops/restore.sh`: database backup and restore (`docs/ops/DISASTER_RECOVERY.md`); `go test ./scripts/ops` needs `TEST_DATABASE_URL`.
- `promtool test rules deploy/prometheus/alerts_test.yml`: test the alert rules; `go test ./deploy` checks that rules and dashboards read existing metrics.

## Coding Style & Naming Conventions
- Go formatting: run `gofmt` (tabs for indentation); keep files gofmt-clean.
- Package naming: lowercase, short, and domain-scoped (`internal/cart`, `internal/order`).
- Exported identifiers: `CamelCase`; unexported helpers: `camelCase`.
- Generated code: keep edits in `internal/db/queries` or schema files, then run `make sqlc`.

## Testing Guidelines
- Use Go’s `testing` package (with `testify` where helpful).
- Test files end with `*_test.go`, colocated with the package.
- A type that wraps `http.ResponseWriter` needs an `Unwrap` method (checked by `internal/httpserver`), or streams behind it cannot flush or extend their deadline.
- `TestDatabaseFaults` (`cmd/api/faults_test.go`) sends every route of the access matrix and fails each of its queries once. The answer must be a `500` with nothing changed. A query the request can do without is listed in `bestEffort`, a route whose repetition completes the change in `repeatable`, each with a reason.
- Store a domain event with `events.Bus.Record` in the transaction of its change, and pass it to `DispatchLogged` after the commit.
- Prefer table-driven tests for handlers/services; keep mocks in `_test.go`.
- Postgres-backed integration tests (for example `internal/campaign/handlers_integration_test.go`) are opt-in: set `TEST_DATABASE_URL` to a migrated database (`make migrate-up` first) and run `go test ./internal/campaign/ -run Integration`; they skip when it is unset.
- `openapi.yaml` is checked against the running router (`cmd/api/contract_*_test.go`). Without a database, `go test ./cmd/api -run TestOpenAPI` compares paths and lints the document. With `TEST_DATABASE_URL` (migrated) and `REDIS_URL` set, it also calls the API and validates every response against its schema. A new endpoint must be called in a `contract_scenarios_*_test.go` scenario (`c.call(request{op: "GET /api/v1/...", as: c.customer, want: 200})`) or be listed in `notExercised` with a reason.
- Every route has an entry in the access matrix (`cmd/api/access_routes_test.go`): who may call it and which ids it takes. The test sends it as every role, another store and another customer. A new table goes into one of the lists in `cmd/api/access_matrix_test.go` unless it has a `tenant_id`.
- Run `make test` before PRs; use `./verify_all.sh` for end-to-end sanity checks.

- Every route needs an entry in `cmd/api/access_routes_test.go`: who may call it, and which resource it names. `TestAccessMatrix` then checks it for guests, customers, every staff role and other stores.

## Handlers
- Scope every query to the tenant, and to the user where the row belongs to one. Answer `404` for a row of somebody else, never `403`.
- Answer errors with `common.WriteError(w, r, err, "do something")`. A mistake of the client is a `common.ErrBadRequest("...")` (or another `*common.AppError`) with a message written for the client; anything else is logged and answered with a general `500`. A test fails when an answer is built from `err.Error()`.

## Commit & Pull Request Guidelines
- Commit history follows Conventional Commits (for example, `feat: ...`, `refactor: ...`).
- Keep commits focused and scoped to one change set.
- PRs should include a clear description, linked issue (if any), and testing notes.
- Include migration or OpenAPI updates when you change DB schema or API contracts.

## graphify

This project has a knowledge graph at graphify-out/ with god nodes, community structure, and cross-file relationships.

When the user types `/graphify`, use the installed graphify skill or instructions before doing anything else.

Rules:
- For codebase questions, first run `graphify query "<question>"` when graphify-out/graph.json exists. Use `graphify path "<A>" "<B>"` for relationships and `graphify explain "<concept>"` for focused concepts. These return a scoped subgraph, usually much smaller than GRAPH_REPORT.md or raw grep output.
- Dirty graphify-out/ files are expected after hooks or incremental updates; dirty graph files are not a reason to skip graphify. Only skip graphify if the task is about stale or incorrect graph output, or the user explicitly says not to use it.
- If graphify-out/wiki/index.md exists, use it for broad navigation instead of raw source browsing.
- Read graphify-out/GRAPH_REPORT.md only for broad architecture review or when query/path/explain do not surface enough context.
- After modifying code, run `graphify update .` to keep the graph current (AST-only, no API cost).
