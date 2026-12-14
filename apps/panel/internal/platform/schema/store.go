// Package schema runs the Go side's migrations: its own Postgres schema `panel`
// and one version table per module (01-target.md, rule 4; decision 30.10). The
// schema `public` stays with Prisma until its last reader has moved.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
	// The database/sql driver goose runs on.
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/platform/*.sql
var platformMigrations embed.FS

//go:embed migrations/memberships/00001_entry_roster_epochs.sql
var entryRosterMigration string

//go:embed migrations/metering/*.sql
var meteringMigrations embed.FS

//go:embed migrations/delivery/*.sql
var deliveryMigrations embed.FS

//go:embed migrations/subscribers/*.sql
var subscriberMigrations embed.FS

// moduleMigrations names each module's migrations and its version table.
func moduleMigrations() (map[string]fs.FS, error) {
	platform, err := fs.Sub(platformMigrations, "migrations/platform")
	if err != nil {
		return nil, fmt.Errorf("platform migrations: %w", err)
	}
	delivery, err := fs.Sub(deliveryMigrations, "migrations/delivery")
	if err != nil {
		return nil, fmt.Errorf("delivery migrations: %w", err)
	}
	subscribers, err := fs.Sub(subscriberMigrations, "migrations/subscribers")
	if err != nil {
		return nil, fmt.Errorf("subscriber migrations: %w", err)
	}
	metering, err := fs.Sub(meteringMigrations, "migrations/metering")
	if err != nil {
		return nil, fmt.Errorf("metering migrations: %w", err)
	}
	return map[string]fs.FS{"metering": metering, "platform": platform, "delivery": delivery, "subscribers": subscribers}, nil
}

// Up brings every module to its newest version, under an advisory lock so two
// starts do not race.
func Up(ctx context.Context, databaseURL string) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS panel`); err != nil {
		return fmt.Errorf("create schema panel: %w", err)
	}
	modules, err := moduleMigrations()
	if err != nil {
		return err
	}
	for name, fsys := range modules {
		provider, err := providerFor(db, name, fsys)
		if err != nil {
			return err
		}
		if _, err := provider.Up(ctx); err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
	}
	return nil
}

func providerFor(db *sql.DB, module string, fsys fs.FS) (*goose.Provider, error) {
	store, err := database.NewStore(goose.DialectPostgres, "panel.goose_"+module)
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", module, err)
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("locker: %w", err)
	}
	provider, err := goose.NewProvider("", db, fsys, goose.WithStore(store), goose.WithSessionLocker(locker))
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", module, err)
	}
	return provider, nil
}

// BootstrapStand prepares the public application tables and the Go roles on the
// explicitly selected development database. Each migration and its Prisma-format
// receipt commit together; a fresh process resumes at the first missing receipt.
func BootstrapStand(ctx context.Context, dsn string, src fs.FS, logger *slog.Logger) error {
	files, err := standPublicFiles(src)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errors.New("invalid stand database configuration")
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return errors.New("cannot connect to stand database")
	}
	defer func() { _ = conn.Close() }()
	// Prisma Migrate uses the same PostgreSQL session advisory lock. Keep this
	// dedicated connection until both the public and private schemas are ready.
	if _, err = conn.ExecContext(ctx, "SELECT pg_advisory_lock(72707369)"); err != nil {
		return fmt.Errorf("lock stand migrations: %w", err)
	}
	if _, err = conn.ExecContext(ctx, "SET search_path TO public"); err != nil {
		return fmt.Errorf("select public schema: %w", err)
	}
	next, err := standHistory(ctx, conn, files)
	if err != nil {
		return err
	}
	for _, file := range files[next:] {
		if err := applyStandMigration(ctx, conn, file); err != nil {
			return fmt.Errorf("public migration %s: %w", file.name, err)
		}
	}
	if err := Up(ctx, dsn); err != nil {
		return fmt.Errorf("initialize Go schema: %w", err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return errors.New("invalid stand database configuration")
	}
	defer pool.Close()
	if err := UpMemberships(ctx, pool, logger); err != nil {
		return fmt.Errorf("initialize workers: %w", err)
	}
	return bootstrapScheduler(ctx, pool, logger)
}

func standHistory(ctx context.Context, conn *sql.Conn, files []standMigration) (int, error) {
	var exists bool
	if err := conn.QueryRowContext(ctx, "SELECT to_regclass('public._prisma_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return 0, fmt.Errorf("locate migration history: %w", err)
	}
	seen := make(map[string]string)
	if exists {
		rows, err := conn.QueryContext(ctx, "SELECT migration_name,checksum,finished_at IS NOT NULL FROM public._prisma_migrations WHERE rolled_back_at IS NULL")
		if err != nil {
			return 0, fmt.Errorf("read migration history: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name, sum string
			var finished bool
			if err := rows.Scan(&name, &sum, &finished); err != nil {
				return 0, fmt.Errorf("scan migration history: %w", err)
			}
			if _, duplicate := seen[name]; !finished || duplicate {
				return 0, errors.New("stand has an unresolved or duplicate migration")
			}
			seen[name] = sum
		}
		if err := rows.Err(); err != nil {
			return 0, fmt.Errorf("read migration history: %w", err)
		}
	}
	if len(seen) > len(files) {
		return 0, errors.New("stand migration history exceeds the selected migration set")
	}
	for _, f := range files[:len(seen)] {
		sum, ok := seen[f.name]
		if !ok || !f.matchesChecksum(sum) {
			return 0, fmt.Errorf("stand history mismatch at %s", f.name)
		}
	}
	if len(seen) == 0 {
		var populated bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relname <> '_prisma_migrations' AND relkind IN ('r','p','v','m','S','f','c'))
			OR EXISTS(SELECT FROM pg_type WHERE typnamespace = 'public'::regnamespace AND typtype IN ('e','d','r'))
			OR EXISTS(SELECT FROM pg_proc WHERE pronamespace = 'public'::regnamespace)`).Scan(&populated); err != nil {
			return 0, fmt.Errorf("inspect public schema: %w", err)
		}
		if populated {
			return 0, errors.New("public stand schema is populated without a committed migration history")
		}
	}
	if !exists {
		_, err := conn.ExecContext(ctx, `CREATE TABLE public._prisma_migrations (
			id VARCHAR(36) PRIMARY KEY NOT NULL, checksum VARCHAR(64) NOT NULL,
			finished_at TIMESTAMPTZ, migration_name VARCHAR(255) NOT NULL, logs TEXT,
			rolled_back_at TIMESTAMPTZ, started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			applied_steps_count INTEGER NOT NULL DEFAULT 0)`)
		if err != nil {
			return 0, fmt.Errorf("create migration history: %w", err)
		}
	}
	return len(seen), nil
}

func applyStandMigration(ctx context.Context, conn *sql.Conn, file standMigration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, file.sql); err != nil {
		return fmt.Errorf("apply SQL: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO public._prisma_migrations
		(id,checksum,migration_name,finished_at,applied_steps_count)
		VALUES(gen_random_uuid()::text,$1,$2,clock_timestamp(),1)`, file.raw, file.name); err != nil {
		return fmt.Errorf("record history: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// UpMemberships prepares the operator worker's private schema. Keep River's own
// commit boundaries: PostgreSQL cannot use a newly added enum value before commit.
func UpMemberships(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	// A dedicated session serializes the series without consuming the migrator's
	// last pool connection (a one-connection pool is valid for the CLI).
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connect membership migration lock: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended('iceslab.migration.memberships',0))"); err != nil {
		return fmt.Errorf("lock membership schema: %w", err)
	}
	if _, err = conn.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS panel"); err != nil {
		return fmt.Errorf("create panel schema: %w", err)
	}
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Schema: "panel", Logger: logger})
	if err != nil {
		return fmt.Errorf("initialize River migrator: %w", err)
	}
	if _, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrate membership jobs: %w", err)
	}
	if _, err = conn.Exec(ctx, "CREATE SEQUENCE IF NOT EXISTS panel.membership_delivery_fence AS bigint NO CYCLE"); err != nil {
		return fmt.Errorf("create delivery revision sequence: %w", err)
	}
	if _, err = conn.Exec(ctx, entryRosterMigration); err != nil {
		return fmt.Errorf("create entry roster checkpoints: %w", err)
	}
	return nil
}

// StandSchedulerSchema keeps its River leader independent of the membership
// and notification workers. Each rescuer must know every kind in its schema.
const StandSchedulerSchema = "panel_scheduler"

// bootstrapScheduler is invoked under the stand's existing migration lock.
func bootstrapScheduler(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS panel_scheduler"); err != nil {
		return fmt.Errorf("create stand scheduler schema: %w", err)
	}
	migrator, err := rivermigrate.New(riverpgxv5.New(pool), &rivermigrate.Config{Schema: StandSchedulerSchema, Logger: logger})
	if err != nil {
		return fmt.Errorf("initialize stand scheduler migrations: %w", err)
	}
	if _, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrate stand scheduler: %w", err)
	}
	return nil
}
