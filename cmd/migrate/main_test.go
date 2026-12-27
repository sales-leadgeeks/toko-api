package main

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// emptyDatabase makes an empty database next to that of TEST_DATABASE_URL.
func emptyDatabase(t *testing.T) (string, *pgx.Conn) {
	t.Helper()
	base := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if base == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	require.NoError(t, err)
	name := "migrate_test_" + time.Now().Format("150405000000")
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	return u.String(), conn
}

func TestUpWaitsForATableInUse(t *testing.T) {
	target, conn := emptyDatabase(t)
	t.Setenv("DATABASE_URL", target)
	upPause = 100 * time.Millisecond
	require.NoError(t, run([]string{"up"}))
	var latest int
	ctx := context.Background()
	require.NoError(t, conn.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&latest))
	for latest > 104 { // the last migration that takes a table is 000104
		require.NoError(t, run([]string{"down"}))
		latest--
	}
	require.NoError(t, run([]string{"down"}))

	tx, err := conn.Begin(ctx) // a long query of the running release
	require.NoError(t, err)
	_, err = tx.Exec(ctx, "SELECT count(*) FROM payments")
	require.NoError(t, err)
	time.AfterFunc(6*time.Second, func() { _ = tx.Rollback(ctx) })
	require.NoError(t, run([]string{"up"}))
	var version int
	var dirty bool
	require.NoError(t, conn.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	require.GreaterOrEqual(t, version, 104)
	require.False(t, dirty)

	// An older release finds a schema it does not know, and has nothing to do.
	_, err = conn.Exec(ctx, "UPDATE schema_migrations SET version = 9999")
	require.NoError(t, err)
	require.NoError(t, run([]string{"up"}))
	_, err = conn.Exec(ctx, "UPDATE schema_migrations SET dirty = true")
	require.NoError(t, err)
	require.Error(t, run([]string{"up"}))
}
