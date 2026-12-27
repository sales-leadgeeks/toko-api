package main

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"github.com/noah-isme/backend-toko/internal/common"
	"github.com/noah-isme/backend-toko/internal/config"
	"github.com/noah-isme/backend-toko/internal/testutil/openapitest"
)

// The contract checks compare the running API with openapi.yaml, the source of
// truth for its clients:
//
//   - this file needs no database: the document is well formed, and its paths
//     are exactly the routes of the router main serves;
//   - contract_live_test.go calls the API and validates what it answers.
const specPath = "../../openapi.yaml"

func loadSpec(t *testing.T) *openapitest.Spec {
	t.Helper()
	spec, err := openapitest.Load(specPath)
	require.NoError(t, err)
	return spec
}

// undocumentedRoutes are served but deliberately left out of openapi.yaml.
var undocumentedRoutes = []string{
	"/debug/pprof", // operators only, mounted when OBS_ENABLE_PPROF is set
}

func TestOpenAPIDocumentIsWellFormed(t *testing.T) {
	for _, problem := range loadSpec(t).Lint() {
		t.Error(problem)
	}
}

func TestOpenAPIPathsMatchRouter(t *testing.T) {
	spec := loadSpec(t)
	served := map[string]bool{}
	for _, op := range routerOperations(t, offlineRouter(t)) {
		served[op] = true
		if !spec.Has(op) {
			t.Errorf("%s is served but missing from openapi.yaml", op)
		}
	}
	for _, op := range spec.Operations() {
		if !served[op] {
			t.Errorf("%s is in openapi.yaml but not served", op)
		}
	}
}

// offlineRouter builds the router of the API without a connection: the pool and
// the Redis client are lazy, and a configured default tenant needs no lookup.
func offlineRouter(t *testing.T) chi.Router {
	t.Helper()
	t.Setenv("TENANT_DEFAULT_ID", "00000000-0000-4000-8000-000000000001")
	cfg, err := config.LoadForTests(map[string]string{"JWT_SECRET": "contract", "DATABASE_URL": "postgres://unused@127.0.0.1:1/unused", "REDIS_URL": "redis://127.0.0.1:1"})
	require.NoError(t, err)
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1, DialerRetries: 1})
	t.Cleanup(func() { _ = rdb.Close() })
	app, err := newAPI(context.Background(), apiDeps{
		Config: cfg, Logger: zerolog.Nop(), Pool: pool, Redis: rdb, Mailer: common.NopEmailSender{},
		MetricsNamespace: "toko", MetricsEnabled: true,
	})
	require.NoError(t, err)
	return app.Router
}

// routerOperations lists the routes of r as "METHOD /path", sorted.
func routerOperations(t *testing.T, r chi.Routes) []string {
	t.Helper()
	seen := map[string]bool{}
	perPath := map[string]int{}
	require.NoError(t, chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		path := normalizeRoutePattern(route)
		for _, prefix := range undocumentedRoutes {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				return nil
			}
		}
		if op := method + " " + path; !seen[op] {
			seen[op] = true
			perPath[path]++
		}
		return nil
	}))
	var ops []string
	for op := range seen {
		method, path, _ := strings.Cut(op, " ")
		// r.Handle registers a path for every method (/metrics): it is
		// documented as the GET that clients use.
		if perPath[path] > 5 && method != http.MethodGet {
			continue
		}
		ops = append(ops, op)
	}
	sort.Strings(ops)
	return ops
}
