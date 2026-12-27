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
	"errors"
	"fmt"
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

	source, err := iofs.New(toko.Migrations, "migrations")
	if err != nil {
		return fmt.Errorf("open embedded migrations: %w", err)
	}

	migrator, err := migrate.NewWithSourceInstance("iofs", source, databaseURL)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() {
		// Both errors are reported, but neither should mask a migration failure.
		if sourceErr, dbErr := migrator.Close(); sourceErr != nil || dbErr != nil {
			fmt.Fprintf(os.Stderr, "migrate: close: source=%v db=%v\n", sourceErr, dbErr)
		}
	}()

	switch command {
	case "up":
		if newer, err := schemaIsNewer(migrator); err != nil || newer {
			return err
		}
		if err := up(migrator); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			return fmt.Errorf("up: %w", err)
		}
		return reportVersion(migrator, "migrations applied")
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

const upAttempts = 6

var upPause = 10 * time.Second // shorter in the test

// up applies the pending migrations. A migration gives up when a query of the running
// release holds a table for longer than its lock_timeout. Every file that sets one can run
// again, so up waits and repeats it.
func up(migrator *migrate.Migrate) error {
	for attempt := 1; ; attempt++ {
		err := migrator.Up()
		var failed database.Error
		var cause *pq.Error
		if attempt == upAttempts || !errors.As(err, &failed) || !errors.As(failed.OrigErr, &cause) || cause.Code != "55P03" {
			return err
		}
		version, _, versionErr := migrator.Version()
		if versionErr != nil {
			return errors.Join(err, versionErr)
		}
		// The failed version is marked as half done; go back to the one before.
		if forceErr := migrator.Force(int(version) - 1); forceErr != nil {
			return errors.Join(err, forceErr)
		}
		fmt.Printf("migration %d waited too long for a table; trying again in %s\n", version, upPause)
		time.Sleep(upPause)
	}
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
		return fmt.Errorf("schema is dirty at version %d: resolve manually, then run 'migrate force <version>'", version)
	}
	fmt.Printf("%s: version %d\n", label, version)
	return nil
}
