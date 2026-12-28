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
	ctx := context.Background()
	var latest, version int
	var dirty bool
	require.NoError(t, conn.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&latest))
	// 000104 is one transaction, 000101 has transactions of its own.
	for _, tc := range []struct {
		before int
		table  string
	}{{103, "payments"}, {100, "reviews"}} {
		for version = latest; version > tc.before; version-- {
			require.NoError(t, run([]string{"down"}))
		}
		tx, err := conn.Begin(ctx) // a long transaction of the running release
		require.NoError(t, err)
		_, err = tx.Exec(ctx, "LOCK TABLE "+tc.table+" IN ROW EXCLUSIVE MODE")
		require.NoError(t, err)
		released := time.AfterFunc(6*time.Second, func() { _ = tx.Rollback(ctx) })
		require.NoError(t, run([]string{"up"}), tc.table)
		require.False(t, released.Stop(), "it had to wait")
		require.NoError(t, conn.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
		require.Equal(t, latest, version)
		require.False(t, dirty)
	}

	// An older release finds a schema it does not know, and has nothing to do.
	_, err := conn.Exec(ctx, "UPDATE schema_migrations SET version = 9999")
	require.NoError(t, err)
	require.NoError(t, run([]string{"up"}))
	_, err = conn.Exec(ctx, "UPDATE schema_migrations SET dirty = true")
	require.NoError(t, err)
	require.Error(t, run([]string{"up"}))
}

// An operator looks at the version, and somebody starts the deploy again, while an index is
// being built. A statement that waits would end the build with a deadlock.
func TestNothingDisturbsAnIndexBeingBuilt(t *testing.T) {
	target, conn := emptyDatabase(t)
	t.Setenv("DATABASE_URL", target)

	alonePause = 50 * time.Millisecond
	require.NoError(t, run([]string{"version"}), "of an empty database")
	require.NoError(t, run([]string{"up"}))
	ctx := context.Background()
	for version := 105; version >= 74; { // 000074 builds an index on orders
		require.NoError(t, run([]string{"down"}))
		require.NoError(t, conn.QueryRow(ctx, "SELECT version FROM schema_migrations").Scan(&version))
	}
	old, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}) // a long report
	require.NoError(t, err)
	_, err = old.Exec(ctx, "SELECT count(*) FROM orders")
	require.NoError(t, err)
	watch, err := pgx.Connect(ctx, target)
	require.NoError(t, err)
	defer func() { _ = watch.Close(ctx) }()

	done := make(chan error, 2)
	go func() { done <- run([]string{"up"}) }()
	require.Eventually(t, func() bool {
		var building bool
		err := watch.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%CREATE%INDEX CONCURRENTLY%' AND wait_event_type = 'Lock' AND pid <> pg_backend_pid())`).Scan(&building)
		return err == nil && building
	}, 20*time.Second, 20*time.Millisecond)
	go func() { done <- run([]string{"up"}) }()
	for range 5 {
		started := time.Now()
		require.ErrorContains(t, run([]string{"version"}), "failed half way", "a running file is marked like a failed one")
		require.Less(t, time.Since(started), time.Second)
	}
	time.Sleep(1500 * time.Millisecond) // longer than deadlock_timeout
	require.NoError(t, old.Rollback(ctx))
	require.NoError(t, <-done)
	require.NoError(t, <-done)
	var invalid int
	require.NoError(t, watch.QueryRow(ctx, "SELECT count(*) FROM pg_index WHERE NOT indisvalid").Scan(&invalid))
	require.Zero(t, invalid)
}

func TestOnlyFilesWithALockTimeoutAreRepeated(t *testing.T) {
	for version, want := range map[uint]bool{101: true, 104: true, 103: false} {
		again, err := canRunAgain(version)
		require.NoError(t, err)
		require.Equal(t, want, again, version)
	}
}
