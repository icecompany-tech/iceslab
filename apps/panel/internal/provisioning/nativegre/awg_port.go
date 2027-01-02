package nativegre

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5" //nolint:depguard // This read port accepts the caller's transaction and uses the existing sqlc store.

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ReadActiveAWGRoute reads the durable route and AWG proof in the caller's
// transaction. The caller owns the consistency locks and checks live authority
// and inventory before using the route.
func ReadActiveAWGRoute(ctx context.Context, tx pgx.Tx, link uuid.UUID, now time.Time) (wire.NativeGREPlan, AWGBinding, error) {
	if tx == nil || link == uuid.Nil || now.IsZero() {
		return wire.NativeGREPlan{}, AWGBinding{}, wire.ErrNativeGREInvalid
	}
	journal := postgresJournal{q: sqlcgen.New(tx), linkID: link}
	record, found, err := journal.Load(ctx)
	if err != nil {
		return wire.NativeGREPlan{}, AWGBinding{}, err
	}
	if !found || record.Status != Active || record.EntryRevoked || record.ExitRevoked {
		return wire.NativeGREPlan{}, AWGBinding{}, wire.ErrNativeGREUnready
	}
	plan := record.Plan
	if plan.LinkID != link || len(plan.Policies) != 1 {
		return wire.NativeGREPlan{}, AWGBinding{}, wire.ErrNativeGREInvalid
	}
	if !now.Add(500 * time.Millisecond).Before(plan.ValidUntil.Truncate(time.Second)) {
		return wire.NativeGREPlan{}, AWGBinding{}, wire.ErrNativeGREUnready
	}
	if err := checkStoredAWGProbes(record, now); err != nil {
		return wire.NativeGREPlan{}, AWGBinding{}, err
	}
	binding, err := journal.readAWG(ctx, record)
	if errors.Is(err, pgx.ErrNoRows) {
		return wire.NativeGREPlan{}, AWGBinding{}, wire.ErrNativeGREUnready
	}
	if err != nil {
		return wire.NativeGREPlan{}, AWGBinding{}, err
	}
	return plan, binding, nil
}

func checkStoredAWGProbes(record Record, now time.Time) error {
	plan := record.Plan
	// Ready verifies the stored probes against the stored plan. The pair
	// and resource values here only establish the expected proof shape.
	pair := wire.NativeGREPair{ID: plan.PairID, Entry: plan.Entry.NativeGREPairSide, Exit: plan.Exit.NativeGREPairSide, Approved: true}
	resources := []wire.NativeGRELocalResources{
		{NodeID: plan.Entry.NodeID},
		{NodeID: plan.Exit.NodeID, AssignedSNAT: []netip.Addr{plan.Policies[0].SNAT}},
	}
	entry := wire.NativeGREAgent{NodeID: plan.Entry.NodeID, Generation: plan.Entry.Generation, NativeGREv1: true}
	exit := wire.NativeGREAgent{NodeID: plan.Exit.NodeID, Generation: plan.Exit.Generation, NativeGREv1: true}
	if err := plan.Ready(pair, resources, entry, exit, record.EntryProbe, record.ExitProbe, now); err != nil {
		return fmt.Errorf("check stored native GRE probes: %w", err)
	}
	return nil
}
