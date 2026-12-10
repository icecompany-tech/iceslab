package app

import (
	"context"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/jackc/pgx/v5/pgxpool"
	"log/slog"
)

// RunStandGeoWorker consumes only the Geo download queue of the configured stand.
func RunStandGeoWorker(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if err := geosets.RunWorker(ctx, pool, logger); err != nil {
		return fmt.Errorf("consume geo downloads: %w", err)
	}
	return nil
}
