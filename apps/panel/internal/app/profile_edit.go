package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilehistory"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

type profileEditEffects struct{ hostDependencies }

func (d profileEditEffects) EnqueueProfileUpdated(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := d.writers.notifications.EnqueueProfileUpdated(ctx, tx, id); err != nil {
		return fmt.Errorf("queue profile update: %w", err)
	}
	return nil
}
func (profileEditEffects) CheckProfileCore(ctx context.Context, tx pgx.Tx, id uuid.UUID, protocol string, engine *string, generation *int, checkRender bool) error {
	err := fleet.CheckCore(ctx, tx, id, protocol, engine, generation)
	if err == nil && checkRender {
		err = fleet.CheckRenderableCore(ctx, tx, id, protocol, engine)
	}
	if err == nil {
		return nil
	}
	var gate *fleet.CoreGateError
	if errors.As(err, &gate) {
		return &profilehistory.EditRefusal{Status: 409, Body: gate.Body}
	}
	return fmt.Errorf("check node for profile edit: %w", err)
}
func (profileEditEffects) ProfileUserCount(ctx context.Context, tx pgx.Tx, id uuid.UUID) (int, error) {
	counts, err := subscribers.NewReach(tx).UsersOfProfiles(ctx, []uuid.UUID{id})
	if err != nil {
		return 0, fmt.Errorf("count affected profile users: %w", err)
	}
	return counts[id], nil
}
