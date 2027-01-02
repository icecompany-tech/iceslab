// Package schema runs Go's private migrations and the canonical public SQL
// history. Public migration receipts remain compatible with Prisma.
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

//go:embed migrations/memberships/00002_inbound_retirements.sql
var inboundRetirementMigration string

//go:embed migrations/memberships/00003_near_limits_receipts.sql
var nearLimitsReceiptMigration string

//go:embed migrations/metering/*.sql
var meteringMigrations embed.FS

//go:embed migrations/delivery/*.sql
var deliveryMigrations embed.FS

//go:embed migrations/subscribers/*.sql
var subscriberMigrations embed.FS

//go:embed migrations/topology/*.sql
var topologyMigrations embed.FS

//go:embed migrations/fleet/*.sql
var fleetMigrations embed.FS

//go:embed migrations/provisioning/*.sql
var provisioningMigrations embed.FS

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
	topology, err := fs.Sub(topologyMigrations, "migrations/topology")
	if err != nil {
		return nil, fmt.Errorf("topology migrations: %w", err)
	}
	fleet, err := fs.Sub(fleetMigrations, "migrations/fleet")
	if err != nil {
		return nil, fmt.Errorf("fleet migrations: %w", err)
	}
	provisioning, err := fs.Sub(provisioningMigrations, "migrations/provisioning")
	if err != nil {
		return nil, fmt.Errorf("provisioning migrations: %w", err)
	}
	return map[string]fs.FS{"fleet": fleet, "metering": metering, "platform": platform, "delivery": delivery, "subscribers": subscribers, "topology": topology, "provisioning": provisioning}, nil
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
	if _, err := db.ExecContext(ctx, "SELECT panel.install_awg_owner_hook()"); err != nil {
		return fmt.Errorf("install AWG account history: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_awg_retired_account_key_hook()"); err != nil {
		return fmt.Errorf("install retired AWG account key guard: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_awg_port_hooks()"); err != nil {
		return fmt.Errorf("install AWG port guards: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_dedicated_cascade_hooks()"); err != nil {
		return fmt.Errorf("install dedicated node cascade guards: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_dedicated_address_hooks()"); err != nil {
		return fmt.Errorf("install dedicated address guards: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_dedicated_binding_hooks()"); err != nil {
		return fmt.Errorf("install dedicated binding guards: %w", err)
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
	return withPublicMigrationLock(ctx, dsn, src, func(conn *sql.Conn, files []standMigration) error {
		if err := migratePublic(ctx, conn, files); err != nil {
			return err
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
	})
}

// MigratePublic applies the canonical public SQL without starting the API or
// initializing the private worker schemas.
func MigratePublic(ctx context.Context, dsn string, src fs.FS) error {
	return withPublicMigrationLock(ctx, dsn, src, func(conn *sql.Conn, files []standMigration) error {
		return migratePublic(ctx, conn, files)
	})
}

// VerifyPublic checks the canonical bundle and the complete active receipt
// history in a read-only transaction. It fails if migrations are pending.
// Receipts attest to history; they do not establish the live schema's DDL.
func VerifyPublic(ctx context.Context, dsn string, src fs.FS) (int, error) {
	var applied int
	err := withPublicMigrationLock(ctx, dsn, src, func(conn *sql.Conn, files []standMigration) error {
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return fmt.Errorf("begin public history verification: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		applied, _, err = readPublicHistory(ctx, tx, files)
		if err != nil {
			return err
		}
		if applied != len(files) {
			return fmt.Errorf("public migrations pending: %d applied of %d; next is %s", applied, len(files), files[applied].name)
		}
		return nil
	})
	return applied, err
}

func withPublicMigrationLock(ctx context.Context, dsn string, src fs.FS, run func(*sql.Conn, []standMigration) error) error {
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
	// Prisma Migrate uses the same PostgreSQL session advisory lock.
	if _, err = conn.ExecContext(ctx, "SELECT pg_advisory_lock(72707369)"); err != nil {
		return fmt.Errorf("lock stand migrations: %w", err)
	}
	if _, err = conn.ExecContext(ctx, "SET search_path TO public"); err != nil {
		return fmt.Errorf("select public schema: %w", err)
	}
	return run(conn, files)
}

func migratePublic(ctx context.Context, conn *sql.Conn, files []standMigration) error {
	next, err := standHistory(ctx, conn, files)
	if err != nil {
		return err
	}
	for _, file := range files[next:] {
		if err := applyStandMigration(ctx, conn, file); err != nil {
			return fmt.Errorf("public migration %s: %w", file.name, err)
		}
	}
	return nil
}

func standHistory(ctx context.Context, conn *sql.Conn, files []standMigration) (int, error) {
	next, exists, err := readPublicHistory(ctx, conn, files)
	if err != nil {
		return 0, err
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
	return next, nil
}

type publicHistoryReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readPublicHistory(ctx context.Context, conn publicHistoryReader, files []standMigration) (int, bool, error) {
	var exists bool
	if err := conn.QueryRowContext(ctx, "SELECT to_regclass('public._prisma_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return 0, false, fmt.Errorf("locate migration history: %w", err)
	}
	var applied int
	if exists {
		// Prisma may record a manually resolved migration after later receipts.
		// Audit timestamps do not define the order of the canonical SQL.
		rows, err := conn.QueryContext(ctx, `SELECT migration_name,checksum,finished_at IS NOT NULL
			FROM public._prisma_migrations WHERE rolled_back_at IS NULL
			ORDER BY migration_name COLLATE "C"`)
		if err != nil {
			return 0, true, fmt.Errorf("read migration history: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name, sum string
			var finished bool
			if err := rows.Scan(&name, &sum, &finished); err != nil {
				return 0, true, fmt.Errorf("scan migration history: %w", err)
			}
			if err := checkPublicReceipt(files, applied, name, sum, finished); err != nil {
				return 0, true, err
			}
			applied++
		}
		if err := rows.Err(); err != nil {
			return 0, true, fmt.Errorf("read migration history: %w", err)
		}
	}
	if applied == 0 {
		var populated bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relname <> '_prisma_migrations' AND relkind IN ('r','p','v','m','S','f','c'))
			OR EXISTS(SELECT FROM pg_type WHERE typnamespace = 'public'::regnamespace AND typtype IN ('e','d','r'))
			OR EXISTS(SELECT FROM pg_proc WHERE pronamespace = 'public'::regnamespace)`).Scan(&populated); err != nil {
			return 0, exists, fmt.Errorf("inspect public schema: %w", err)
		}
		if populated {
			return 0, exists, errors.New("public stand schema is populated without a committed migration history")
		}
	}
	return applied, exists, nil
}

func checkPublicReceipt(files []standMigration, index int, name, checksum string, finished bool) error {
	if index == len(files) {
		return errors.New("public migration history exceeds the selected migration set")
	}
	expected := files[index]
	if name != expected.name {
		return fmt.Errorf("public migration history does not match canonical prefix at %s", expected.name)
	}
	if !finished {
		return fmt.Errorf("public migration %s has an unresolved receipt", expected.name)
	}
	if !expected.matchesChecksum(checksum) {
		return fmt.Errorf("public migration %s checksum mismatch", expected.name)
	}
	return nil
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
	if _, err = conn.Exec(ctx, inboundRetirementMigration); err != nil {
		return fmt.Errorf("create inbound retirement receipts: %w", err)
	}
	if _, err = conn.Exec(ctx, nearLimitsReceiptMigration); err != nil {
		return fmt.Errorf("create near-limits receipts: %w", err)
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
