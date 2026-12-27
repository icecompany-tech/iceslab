package nativegre

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type revokeEndpoint interface {
	Revoke(context.Context, Fence) (Fence, error)
}

// RecoveryBatch returns a page at a fixed cutoff, starting after the given
// tuple. A zero cursor starts the scan. Link ID breaks equal expiry ties.
func (s *PostgresStore) RecoveryBatch(ctx context.Context, cutoff time.Time, after RecoveryCandidate, limit int32) ([]RecoveryCandidate, error) {
	return s.recoveryBatch(ctx, cutoff, after, limit)
}

type RecoveryCandidate struct {
	LinkID     uuid.UUID
	ValidUntil time.Time
}

// RecoverLink uses the pinned lock session for the journal and registered
// agent lookup. Its transport surface can only revoke.
func (s *PostgresStore) RecoverLink(ctx context.Context, linkID uuid.UUID, now func() time.Time) error {
	if now == nil {
		return wire.ErrNativeGREInvalid
	}
	err := s.withLink(ctx, linkID, func(j postgresJournal) error {
		transport, closeAgents := registeredRevoker(j)
		defer closeAgents()
		return recoverJournal(ctx, j, linkID, now, transport)
	})
	if err != nil {
		return fmt.Errorf("recover native GRE link: %w", err)
	}
	return nil
}

func recoverJournal(ctx context.Context, j Journal, linkID uuid.UUID, now func() time.Time, agent revokeEndpoint) error {
	record, found, err := j.Load(ctx)
	if err != nil {
		return fmt.Errorf("load native GRE recovery state: %w", err)
	}
	if !found {
		return nil
	}
	if record.Plan.LinkID != linkID || revisionNumber(record.Plan.Revision) == 0 {
		return ErrStaleRevision
	}
	switch record.Status {
	case Revoked:
		return nil
	case Active:
		if now().Before(record.Plan.ValidUntil) {
			return nil
		}
	case Applying, Revoking:
	default:
		return ErrStaleRevision
	}
	// Recovery carries the job's deadline through each bounded RPC. If the
	// budget runs out, the durable record remains eligible on the next sweep.
	return withdraw(ctx, j, &record, agent)
}

func registeredRevoker(j postgresJournal) (revokeEndpoint, func()) {
	agents := fleet.NewUserTransport(fleet.NewNodes(j.conn))
	return fleet.NativeGRETransport{Agents: agents}, agents.CloseIdleConnections
}
