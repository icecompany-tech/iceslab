package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func runAPIStand(ctx context.Context, args []string, logger *slog.Logger) error {
	notify := settings.NotificationsFromEnv(func(key string) (string, bool) {
		return os.LookupEnv("ICESLAB_STAND_" + key)
	})
	// Old releases launched these two consumers through api-stand.
	if len(args) == 2 && args[0] == "worker" && (args[1] == "geo" || args[1] == "scheduler") {
		return runWorker(ctx, args[1], logger)
	}
	if len(args) == 2 && args[0] == "first-admin" {
		cfg, err := settings.APIStandFromEnv(os.LookupEnv)
		if err != nil {
			return errors.New("first admin requires a configured API")
		}
		return firstAdmin(ctx, cfg.Listen, args[1], os.Stdin)
	}
	if len(args) != 0 {
		if args[0] != "migrate" || len(args) > 2 {
			return errors.New("usage: iceslab api [first-admin username | migrate [migration-directory] | openapi [path]]")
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
