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
)

func runUserUpdateStand(ctx context.Context, args []string, logger *slog.Logger) error {
	notify := settings.NotificationsFromEnv(func(key string) (string, bool) {
		return os.LookupEnv("ICESLAB_STAND_" + key)
	})
	switch {
	case len(args) == 0:
		cfg, err := settings.UserUpdateStandFromEnv(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("user update stand: %w", err)
		}
		if err := app.RunUserUpdateStand(ctx, cfg, notify, version, logger); err != nil {
			return fmt.Errorf("serve user update stand: %w", err)
		}
		return nil
	case len(args) == 2 && args[0] == "worker" && args[1] == "notifications":
		dsn, err := settings.UserUpdateStandDatabase(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("notifications stand: %w", err)
		}
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return errors.New("invalid stand database configuration")
		}
		defer pool.Close()
		if err := webhooks.Run(ctx, pool, notify, logger); err != nil {
			return errors.New("stand notification worker failed")
		}
		return nil
	default:
		return errors.New("usage: iceslab user-update-stand [worker notifications]")
	}
}
