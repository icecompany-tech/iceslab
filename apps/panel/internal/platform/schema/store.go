// Package schema runs the Go side's migrations: its own Postgres schema `panel`
// and one version table per module (01-target.md, rule 4; decision 30.10). The
// schema `public` stays with Prisma until its last reader has moved.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
	"github.com/pressly/goose/v3/lock"
	// The database/sql driver goose runs on.
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/platform/*.sql
var platformMigrations embed.FS

// moduleMigrations names each module's migrations and its version table.
func moduleMigrations() (map[string]fs.FS, error) {
	platform, err := fs.Sub(platformMigrations, "migrations/platform")
	if err != nil {
		return nil, fmt.Errorf("platform migrations: %w", err)
	}
	return map[string]fs.FS{"platform": platform}, nil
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
