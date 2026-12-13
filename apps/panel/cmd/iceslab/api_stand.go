package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func runAPIStand(ctx context.Context, args []string, logger *slog.Logger) error {
	notify := settings.NotificationsFromEnv(func(key string) (string, bool) {
		return os.LookupEnv("ICESLAB_STAND_" + key)
	})
	if len(args) == 2 && args[0] == "worker" && args[1] == "geo" {
		dsn, err := settings.UserUpdateStandDatabase(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("stand geo database: %w", err)
		}
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return errors.New("invalid stand geo database configuration")
		}
		defer pool.Close()
		if err = app.RunStandGeoWorker(ctx, pool, logger); err != nil {
			return fmt.Errorf("run stand geo worker: %w", err)
		}
		return nil
	}
	if len(args) == 2 && args[0] == "worker" && args[1] == "scheduler" {
		cfg, err := settings.StandWorkerStores(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("stand scheduler stores: %w", err)
		}
		pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
		if err != nil {
			return errors.New("invalid stand scheduler database configuration")
		}
		defer pool.Close()
		if err = app.RunStandScheduler(ctx, pool, notify, logger, cfg.RedisURL); err != nil {
			return fmt.Errorf("run stand scheduler: %w", err)
		}
		return nil
	}
	if len(args) == 2 && args[0] == "first-admin" {
		cfg, err := settings.APIStandFromEnv(os.LookupEnv)
		if err != nil {
			return errors.New("first admin requires a configured api-stand")
		}
		return firstAdmin(ctx, cfg.Settings.Listen, args[1], os.Stdin)
	}
	if len(args) != 0 {
		if args[0] != "migrate" || len(args) > 2 {
			return errors.New("usage: iceslab api-stand [first-admin username | migrate [migration-directory] | worker scheduler | worker geo]")
		}
		dsn, err := settings.UserUpdateStandDatabase(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("api stand: %w", err)
		}
		directory := "/usr/local/share/iceslab/migrations"
		if len(args) == 2 {
			directory = args[1]
		}
		if err := schema.BootstrapStand(ctx, dsn, os.DirFS(directory), logger); err != nil {
			return fmt.Errorf("initialize api stand: %w", err)
		}
		return nil
	}
	cfg, err := settings.APIStandFromEnv(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("api stand: %w", err)
	}

	if err := app.RunAPIStand(ctx, cfg, notify, version, logger); err != nil {
		return fmt.Errorf("serve api stand: %w", err)
	}
	return nil
}
