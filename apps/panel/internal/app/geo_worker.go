package app

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RunStandGeoWorker consumes only the Geo download queue of the configured stand.
func RunStandGeoWorker(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	q, err := membership.NewQueue(pool, logger)
	if err != nil {
		return fmt.Errorf("open rule refresh redraw queue: %w", err)
	}
	r := geoSnapshotReader{pool: pool, sets: routing.NewGeoSets(pool)}
	redraw := func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		plan, err := r.open(tx).Plan(ctx, id)
		if err != nil {
			return fmt.Errorf("plan rule refresh redraw: %w", err)
		}
		for _, node := range plan.Nodes {
			// Explicitly pinned versions remain in force until operator rollout.
			if node.From == nil && len(node.FilesToSend) > 0 {
				if err := q.EnqueueInboundSync(ctx, tx, node.ID); err != nil {
					return fmt.Errorf("queue rule refresh redraw: %w", err)
				}
			}
		}
		return nil
	}
	if err := geosets.RunWorker(ctx, pool, logger, redraw); err != nil {
		return fmt.Errorf("consume geo downloads: %w", err)
	}
	return nil
}
