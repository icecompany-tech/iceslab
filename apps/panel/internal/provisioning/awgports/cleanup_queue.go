package awgports

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CleanupTarget identifies one durable withdrawal. It carries no authority
// to release a port or to choose an endpoint.
type CleanupTarget struct {
	DeviceID, ReservationID uuid.UUID
	Revision                int64
}

// WithdrawAbandoned recovers interrupted dispatches without ever issuing
// PREPARE or ARM. Only a verified cleanup receipt can release their slots.
func WithdrawAbandoned(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	if pool == nil {
		return 0, ErrChanged
	}
	return sqlcgen.New(pool).WithdrawAbandonedAWGPorts(ctx)
}

// ClaimCleanup schedules a later retry before returning a single due row.
// Release removes the queue entry in the same transaction as the receipt.
func ClaimCleanup(ctx context.Context, pool *pgxpool.Pool) (CleanupTarget, bool, error) {
	if pool == nil {
		return CleanupTarget{}, false, ErrChanged
	}
	row, err := sqlcgen.New(pool).ClaimAWGPortCleanup(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return CleanupTarget{}, false, nil
	}
	if err != nil {
		return CleanupTarget{}, false, fmt.Errorf("claim AWG port cleanup: %w", err)
	}
	return CleanupTarget{DeviceID: row.DeviceID, ReservationID: row.ReservationID, Revision: row.Revision}, true, nil
}
