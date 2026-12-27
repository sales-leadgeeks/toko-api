package ops_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	toko "github.com/noah-isme/backend-toko"
	dbgen "github.com/noah-isme/backend-toko/internal/db/gen"
	"github.com/noah-isme/backend-toko/internal/testutil/pgfixture"
)

// server creates databases next to the test database.
type server struct {
	t    *testing.T
	url  *url.URL
	name string
}

func newServer(t *testing.T) *server {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping the backup test")
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		require.Empty(t, os.Getenv("CI"), "CI needs the PostgreSQL client tools for this test")
		t.Skip("pg_dump not installed; skipping the backup test")
	}
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return &server{t: t, url: u, name: strings.TrimPrefix(u.Path, "/")}
}

func (s *server) exec(dsn, sql string) {
	s.t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(s.t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(context.Background(), sql)
	require.NoError(s.t, err, sql)
}

// database creates an empty database and returns its name and URL.
func (s *server) database() (string, string) {
	s.t.Helper()
	name := s.name + "_ops_" + pgfixture.RandSuffix()
	s.exec(s.url.String(), "CREATE DATABASE "+name)
	s.t.Cleanup(func() { s.exec(s.url.String(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") })
	u := *s.url
	u.Path = "/" + name
	return name, u.String()
}

// shop returns a migrated database with orders, payments and odd values in it.
func (s *server) shop() string {
	s.t.Helper()
	_, dsn := s.database()
	source, err := iofs.New(toko.Migrations, "migrations")
	require.NoError(s.t, err)
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	require.NoError(s.t, err)
	require.NoError(s.t, m.Up())
	srcErr, dbErr := m.Close()
	require.NoError(s.t, errors.Join(srcErr, dbErr))

	s.t.Setenv("TEST_DATABASE_URL", dsn)
	db := pgfixture.Open(s.t)
	for range 3 {
		tenant := db.Tenant()
		user, _ := db.User()
		product, variant := db.Variant(tenant, 50)
		for range 4 {
			db.Order(pgfixture.OrderOpts{
				TenantID: tenant, UserID: user, PaymentExpiresAt: time.Now().Add(time.Hour), PaymentStatus: dbgen.PaymentStatusPENDING,
				Lines: []pgfixture.Line{{ProductID: product, VariantID: variant, Qty: 2, FlashSale: true}},
			})
		}
	}
	s.exec(dsn, `INSERT INTO domain_events (topic, aggregate_id, payload)
		SELECT 'order.paid', gen_random_uuid(), jsonb_build_object('n', i, 'text', E'tab\t "quote" \\ back é 店') FROM generate_series(1, 2500) i`)
	return dsn
}

// fingerprint describes the content and the definitions of a database.
func fingerprint(t *testing.T, dsn string) map[string]string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	list := func(sql string) []string {
		rows, err := conn.Query(ctx, sql)
		require.NoError(t, err)
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return out
	}
	// Postgres writes the casts of a CHECK on a varchar column differently after
	// a restore; the meaning is the same.
	const constraints = `SELECT conname || ' ' || regexp_replace(pg_get_constraintdef(oid), '::(text|character varying)|[][()]', '', 'g') || ' ' || convalidated
		FROM pg_constraint WHERE connamespace = 'public'::regnamespace ORDER BY 1`
	out := map[string]string{
		"indexes":     strings.Join(list(`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' ORDER BY 1`), "\n"),
		"constraints": strings.Join(list(constraints), "\n"),
		"triggers":    strings.Join(list(`SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE NOT tgisinternal ORDER BY 1`), "\n"),
		"extensions":  strings.Join(list(`SELECT extname FROM pg_extension ORDER BY 1`), "\n"),
	}
	for _, table := range list(`SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname = 'public'`) {
		out[table] = strings.Join(list(fmt.Sprintf(`SELECT count(*) || md5(coalesce(string_agg(r::text, '|' ORDER BY r::text), '')) FROM %s r`, table)), "")
	}
	return out
}

// requireSame compares fingerprints and names what differs.
func requireSame(t *testing.T, want, got map[string]string, msg ...any) {
	t.Helper()
	require.Equal(t, slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got)), msg...)
	for name := range want {
		require.Equal(t, strings.Split(want[name], "\n"), strings.Split(got[name], "\n"), "%s differs", name)
	}
}

func run(t *testing.T, env []string, script string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "ENV_FILE=/nonexistent")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	t.Logf("%s %v:\n%s", script, args, out)
	return cmd.ProcessState.ExitCode(), string(out)
}

func backup(t *testing.T, dsn, dir string) string {
	t.Helper()
	code, out := run(t, []string{"DATABASE_URL=" + dsn, "BACKUP_DIR=" + dir}, "backup.sh")
	require.Zero(t, code, out)
	dumps, err := filepath.Glob(filepath.Join(dir, "toko-*.dump"))
	require.NoError(t, err)
	require.Len(t, dumps, 1)
	return dumps[0]
}

func TestBackupAndRestore(t *testing.T) {
	s := newServer(t)
	shop := s.shop()
	dir := filepath.Join(t.TempDir(), "my backups")
	dump := backup(t, shop, dir)
	base := strings.TrimSuffix(dump, ".dump")
	for _, suffix := range []string{".dump", ".rows", ".sha256"} {
		info, err := os.Stat(base + suffix)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "customer data is private")
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".partial*"))
	require.NoError(t, err)
	require.Empty(t, leftovers)
	want := fingerprint(t, shop)

	t.Run("into an empty database", func(t *testing.T) {
		_, target := s.database()
		code, out := run(t, []string{"TARGET_DATABASE_URL=" + target}, "restore.sh", dump)
		require.Zero(t, code)
		require.Contains(t, out, "2500  public.domain_events")
		require.Regexp(t, `restored \d+ tables, \d+ rows; schema version \d+\n`, out)
		requireSame(t, want, fingerprint(t, target))
	})

	// pg_restore 17 and later write a setting that an older server refuses.
	t.Run("with a newer client", func(t *testing.T) {
		real, err := exec.LookPath("pg_restore")
		require.NoError(t, err)
		bin := t.TempDir()
		stub := "#!/bin/bash\nset -o pipefail\n" + real + ` "$@" | sed '0,/^SET lock_timeout = 0;$/s//&\nSET transaction_timeout = 0;/'` + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "pg_restore"), []byte(stub), 0o755))
		_, target := s.database()
		code, _ := run(t, []string{"TARGET_DATABASE_URL=" + target, "PATH=" + bin + ":" + os.Getenv("PATH")}, "restore.sh", dump)
		require.Zero(t, code)
		requireSame(t, want, fingerprint(t, target))
	})

	t.Run("a database with data needs its name", func(t *testing.T) {
		name, target := s.database()
		s.exec(target, `CREATE TABLE keep (id int); INSERT INTO keep VALUES (1)`)
		before := fingerprint(t, target)
		for _, args := range [][]string{{dump}, {"--replace=other", dump}} {
			code, out := run(t, []string{"TARGET_DATABASE_URL=" + target}, "restore.sh", args...)
			require.Equal(t, 1, code)
			require.Contains(t, out, "pass --replace="+name)
			requireSame(t, before, fingerprint(t, target))
		}
		code, _ := run(t, []string{"TARGET_DATABASE_URL=" + target}, "restore.sh", "--replace="+name, dump)
		require.Zero(t, code)
		requireSame(t, want, fingerprint(t, target), "nothing of the old content is left")
	})

	t.Run("a damaged backup is refused", func(t *testing.T) {
		name, target := s.database()
		s.exec(target, `CREATE TABLE keep (id int); INSERT INTO keep VALUES (1)`)
		before := fingerprint(t, target)
		damaged := filepath.Join(t.TempDir(), filepath.Base(dump))
		content, err := os.ReadFile(dump)
		require.NoError(t, err)
		rows, err := os.ReadFile(base + ".rows")
		require.NoError(t, err)
		write := func(dump, rows []byte, sums string) {
			b := strings.TrimSuffix(damaged, ".dump")
			require.NoError(t, os.WriteFile(damaged, dump, 0o600))
			require.NoError(t, os.WriteFile(b+".rows", rows, 0o600))
			if sums != "" {
				require.NoError(t, os.WriteFile(b+".sha256", []byte(sums), 0o600))
			}
		}
		sums := func(dump, rows []byte) string {
			n := filepath.Base(damaged)
			return fmt.Sprintf("%x  %s\n%x  %s.rows\n", sha256.Sum256(dump), n, sha256.Sum256(rows), strings.TrimSuffix(n, ".dump"))
		}
		restore := func(want string) {
			t.Helper()
			code, out := run(t, []string{"TARGET_DATABASE_URL=" + target}, "restore.sh", "--replace="+name, damaged)
			require.Equal(t, 1, code)
			require.Contains(t, out, want)
		}
		write(content, rows, "")
		restore("the backup is incomplete")
		half := content[:len(content)/2]
		write(half, rows, sums(content, rows))
		restore("the checksum does not match")
		requireSame(t, before, fingerprint(t, target))
		// Even a dump that breaks off while it is restored changes nothing.
		write(half, rows, sums(half, rows))
		restore("the database was not changed")
		requireSame(t, before, fingerprint(t, target))
		// Missing rows are noticed.
		fewer := []byte(strings.Replace(string(rows), "public.domain_events\t2500", "public.domain_events\t2501", 1))
		require.NotEqual(t, rows, fewer)
		write(content, fewer, sums(content, fewer))
		restore("row counts differ")
	})
}

func TestBackupKeepsTheNewest(t *testing.T) {
	s := newServer(t)
	_, dsn := s.database()
	s.exec(dsn, `CREATE TABLE t (id int)`)
	dir := t.TempDir()
	for _, name := range []string{"toko-20260101T000000Z", "toko-20260102T000000Z", "toko-20260103T000000Z"} {
		for _, suffix := range []string{".dump", ".rows", ".sha256"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+suffix), nil, 0o600))
		}
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.sha256"), nil, 0o600))
	code, _ := run(t, []string{"DATABASE_URL=" + dsn, "BACKUP_DIR=" + dir, "BACKUP_KEEP=2"}, "backup.sh")
	require.Zero(t, code)
	left, err := filepath.Glob(filepath.Join(dir, "*.sha256"))
	require.NoError(t, err)
	require.Len(t, left, 3, "%v", left)
	require.NoFileExists(t, filepath.Join(dir, "toko-20260102T000000Z.dump"))
	require.FileExists(t, filepath.Join(dir, "toko-20260103T000000Z.dump"))
	require.FileExists(t, filepath.Join(dir, "notes.sha256"))
}

func TestBackupFailures(t *testing.T) {
	s := newServer(t)
	dir := t.TempDir()
	_, empty := s.database()
	u := *s.url
	u.Path = "/does_not_exist"
	u.User = url.UserPassword(u.User.Username(), "hidden pass%word")
	for name, tc := range map[string]struct{ env, want string }{
		"no url":         {"DATABASE_URL=", "set DATABASE_URL"},
		"empty database": {"DATABASE_URL=" + empty, "has no tables"},
		"no database":    {"DATABASE_URL=" + u.String(), "FATAL"},
	} {
		code, out := run(t, []string{tc.env, "BACKUP_DIR=" + dir}, "backup.sh")
		require.NotZero(t, code, name)
		require.Contains(t, out, tc.want, name)
		require.NotContains(t, out, "hidden", name)
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "a failed backup leaves nothing behind")

	// The URL can come from the service's environment file.
	envFile := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(envFile, []byte("PORT=1\nDATABASE_URL=\""+empty+"\"\n"), 0o600))
	_, out := run(t, []string{"DATABASE_URL=", "ENV_FILE=" + envFile, "BACKUP_DIR=" + dir}, "backup.sh")
	require.Contains(t, out, "has no tables")
}

// The password reaches the client through the environment, decoded.
func TestURLIsSplit(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:p%40ss%25%2Fw@h:5432/db?sslmode=disable": "postgres://u@h:5432/db?sslmode=disable p@ss%/w",
		"postgresql://u:a:b\\n@h/db":                           "postgresql://u@h/db a:b\\n",
		"postgres://u@h/db":                                    "postgres://u@h/db ",
		"postgres://h/db?password=x":                           "postgres://h/db?password=x ",
	} {
		cmd := exec.Command("bash", "-c", `set -u; . ./pgurl.sh; use_url "$1"; printf '%s %s' "$PGURL" "${PGPASSWORD:-}"`, "bash", in)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err)
		require.Equal(t, want, string(out))
	}
}
