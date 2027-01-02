package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

const workerUsage = "usage: iceslab worker memberships | scheduler | geo | notifications"

func workerSettings(role string, lookup func(string) (string, bool)) (settings.Settings, error) {
	switch role {
	case "scheduler":
		cfg, err := settings.StandWorkerStores(lookup)
		if err != nil {
			return settings.Settings{}, fmt.Errorf("scheduler stores: %w", err)
		}
		return cfg, nil
	case "memberships", "geo", "notifications":
		dsn, err := settings.UserUpdateStandDatabase(lookup)
		if err != nil {
			return settings.Settings{}, fmt.Errorf("%s database: %w", role, err)
		}
		return settings.Settings{DatabaseURL: dsn}, nil
	default:
		return settings.Settings{}, errors.New(workerUsage)
	}
}

func runWorker(ctx context.Context, role string, logger *slog.Logger) error {
	cfg, err := workerSettings(role, os.LookupEnv)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("invalid worker database configuration")
	}
	defer pool.Close()
	logger = logger.With("worker", role)
	notify := settings.NotificationsFromEnv(func(key string) (string, bool) {
		return os.LookupEnv("ICESLAB_STAND_" + key)
	})
	switch role {
	case "memberships":
		err = membership.Run(ctx, pool, logger)
	case "geo":
		err = app.RunStandGeoWorker(ctx, pool, logger)
	case "scheduler":
		err = app.RunStandScheduler(ctx, pool, notify, logger, cfg.RedisURL)
	case "notifications":
		err = webhooks.Run(ctx, pool, notify, logger)
	default:
		return errors.New(workerUsage)
	}
	if err != nil {
		return fmt.Errorf("%s worker: %w", role, err)
	}
	return nil
}
