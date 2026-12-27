// Command migrate applies the embedded database migrations.
//
// It exists so a deployment can migrate itself: the runtime image carries no
// SQL files, and requiring operators to run the golang-migrate CLI out of band
// means the schema can silently lag behind the code that needs it.
//
// Usage:
//
//	migrate up            apply all pending migrations (default)
//	migrate down          roll back the most recent migration
//	migrate version       print the current version and dirty state
//	migrate force <ver>   clear a dirty state by pinning the version
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/joho/godotenv"
	"github.com/lib/pq"

	toko "github.com/noah-isme/backend-toko"
)

func main() {
	_ = godotenv.Load()
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "migrate: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "up"
	if len(args) > 0 {
		command = args[0]
	}

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}

	if command == "up" {
		return up(databaseURL)
	}
	migrator, err := open(databaseURL)
	if err != nil {
		return err
	}
	defer closeMigrator(migrator)

	switch command {
	case "down":
		if err := migrator.Steps(-1); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return fmt.Errorf("down: %w", err)
		}
		return reportVersion(migrator, "rolled back one migration")
	case "version":
		return reportVersion(migrator, "current schema")
	case "force":
		if len(args) < 2 {
			return errors.New("force requires a version argument")
		}
		version, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("force: invalid version %q: %w", args[1], err)
		}
		if err := migrator.Force(version); err != nil {
			return fmt.Errorf("force: %w", err)
		}
		return reportVersion(migrator, "forced schema")
	default:
		return fmt.Errorf("unknown command %q (want up, down, version or force)", command)
	}
}

func open(databaseURL string) (*migrate.Migrate, error) {
	source, err := iofs.New(toko.Migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}
	migrator, err := migrate.NewWithSourceInstance("iofs", source, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return migrator, nil
}

// closeMigrator reports what goes wrong, but does not mask a migration failure.
func closeMigrator(migrator *migrate.Migrate) {
	if sourceErr, dbErr := migrator.Close(); sourceErr != nil || dbErr != nil {
		fmt.Fprintf(os.Stderr, "migrate: close: source=%v db=%v\n", sourceErr, dbErr)
	}
}

const upAttempts = 6

var upPause = 10 * time.Second // shorter in the test

// up applies the pending migrations. A migration gives up when a query of the running
// release holds a table for longer than its lock_timeout, or in a deadlock with one. Every
// file that sets a lock_timeout can run again, so up waits and repeats it.
func up(databaseURL string) error {
	attempts := map[uint]int{} // of each file
	for {
		waited, err := upOnce(databaseURL)
		if !waited {
			return err
		}
		// On a new connection: a file with transactions of its own leaves the old one in a
		// failed transaction. The failed version is marked as half done; go back to the one
		// before.
		version, forceErr := stepBack(databaseURL)
		if forceErr != nil {
			return errors.Join(err, forceErr)
		}
		if attempts[version]++; attempts[version] == upAttempts {
			return fmt.Errorf("migration %d did not get its tables in %d attempts, and nothing of it is applied; run it again at a quiet time: %w", version, upAttempts, err)
		}
		fmt.Printf("migration %d waited too long for a table; trying again in %s\n", version, upPause)
		time.Sleep(upPause)
	}
}

// upOnce reports in waited that a migration could not get a lock in time.
func upOnce(databaseURL string) (waited bool, err error) {
	migrator, err := open(databaseURL)
	if err != nil {
		return false, err
	}
	defer closeMigrator(migrator)
	if newer, err := schemaIsNewer(migrator); err != nil || newer {
		return false, err
	}
	if err := migrator.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		var failed database.Error
		var cause *pq.Error
		waited = errors.As(err, &failed) && errors.As(failed.OrigErr, &cause) && (cause.Code == "55P03" || cause.Code == "40P01")
		return waited, fmt.Errorf("up: %w", err)
	}
	return false, reportVersion(migrator, "migrations applied")
}

func stepBack(databaseURL string) (version uint, err error) {
	migrator, err := open(databaseURL)
	if err != nil {
		return 0, err
	}
	defer closeMigrator(migrator)
	version, dirty, err := migrator.Version()
	if err != nil || !dirty {
		return version, errors.Join(err, fmt.Errorf("version %d is not marked as failed", version))
	}
	if again, err := canRunAgain(version); err != nil || !again {
		return version, errors.Join(err, fmt.Errorf("migration %d failed half way and is not repeated", version))
	}
	return version, migrator.Force(int(version) - 1)
}

// canRunAgain says whether a file sets a lock_timeout. The others build an index, which can
// also run into a timeout of the database: an unfinished index stays then, and a second run
// would keep it.
func canRunAgain(version uint) (bool, error) {
	names, err := fs.Glob(toko.Migrations, fmt.Sprintf("migrations/%06d_*.up.sql", version))
	if err != nil || len(names) != 1 {
		return false, errors.Join(err, fmt.Errorf("find migration %d", version))
	}
	content, err := toko.Migrations.ReadFile(names[0])
	return bytes.Contains(content, []byte("lock_timeout")), err
}

// schemaIsNewer reports a schema that a later release has migrated already. Migrations
// only add to it, so an older release has nothing to do and can be deployed.
func schemaIsNewer(migrator *migrate.Migrate) (bool, error) {
	version, dirty, err := migrator.Version()
	if errors.Is(err, migrate.ErrNilVersion) || err == nil && dirty {
		return false, nil // Up tells what is wrong
	}
	if err != nil {
		return false, fmt.Errorf("read version: %w", err)
	}
	files, err := toko.Migrations.ReadDir("migrations")
	if err != nil {
		return false, fmt.Errorf("read embedded migrations: %w", err)
	}
	latest := uint64(0)
	for _, file := range files {
		number, _, _ := strings.Cut(file.Name(), "_")
		n, _ := strconv.ParseUint(number, 10, 32)
		latest = max(latest, n)
	}
	if uint64(version) <= latest {
		return false, nil
	}
	fmt.Printf("the schema (version %d) is newer than this release (version %d); nothing to apply\n", version, latest)
	return true, nil
}

func reportVersion(migrator *migrate.Migrate, label string) error {
	version, dirty, err := migrator.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		fmt.Printf("%s: no migrations applied yet\n", label)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read version: %w", err)
	}
	// A dirty schema means a previous run failed partway. Exiting non-zero stops
	// a rollout from proceeding against a half-migrated database.
	if dirty {
		return fmt.Errorf("migration %d failed half way: resolve it (RUNBOOK, \"When a migration fails\"), then run 'migrate force %d' and 'migrate up'", version, version-1)
	}
	fmt.Printf("%s: version %d\n", label, version)
	return nil
}
