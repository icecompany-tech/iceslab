package nativegre

import (
	"context"
	"encoding/hex"
	"strconv"
	"time"
)

// InventorySource selects the recovered executor's source when present.
// Do not fall back to an unpartitioned view after a failed observation.
func (c *Control) InventorySource() func(context.Context) (NativeGREInventory, error) {
	if !c.Configured() {
		return nil
	}
	e := c.executor
	e.inventoryMu.Lock()
	defer e.inventoryMu.Unlock()
	if e.inventory == nil {
		return nil
	}
	return e.inventory.Snapshot
}

// CheckInventoryOwners corroborates managed claims with this generation's
// journal. The inventory source must independently verify kernel ownership.
func (c *Control) CheckInventoryOwners(ctx context.Context, snapshot NativeGREInventory) error {
	if len(snapshot.Managed) == 0 && len(snapshot.Retained) == 0 {
		return nil
	}
	if !c.MatchesLocalEndpoint(snapshot.NodeID, snapshot.Generation) {
		return ErrNativeGREUnready
	}

	e := c.executor
	now := e.now()
	deadline := snapshot.ObservedAt.Add(NativeGREInventoryMaxAge)
	if snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.After(now) || !now.Before(deadline) {
		return ErrNativeGREUnready
	}
	ctx, cancel := context.WithTimeout(ctx, deadline.Sub(now))
	defer cancel()

	// Check one slot at a time. The file journal uses a single gate for all slots.
	for _, claim := range snapshot.Managed {
		until, err := e.inventoryOwnerDeadline(ctx, claim)
		if err != nil {
			return err
		}
		if until.Before(deadline) {
			deadline = until
		}
	}
	for _, claim := range snapshot.Retained {
		if claim.ActiveUntil != nil {
			return ErrNativeGREUnready
		}
		if err := e.checkRetainedOwner(ctx, claim); err != nil {
			return err
		}
	}
	if ctx.Err() != nil || !e.now().Before(deadline) {
		return ErrNativeGREUnready
	}
	return nil
}

func (e *Executor) checkRetainedOwner(ctx context.Context, claim NativeGREManagedClaim) error {
	slot := Slot{Namespace: e.local.Namespace, NodeID: e.local.NodeID, LinkID: claim.LinkID}
	unlock, err := e.journal.Lock(ctx, slot)
	if err != nil {
		return ErrNativeGREUnready
	}
	defer unlock()
	rec, err := e.loadInventory(ctx, slot)
	if err != nil || rec.Phase != Closed || rec.Owner.Slot != slot || rec.Owner.AttemptID != claim.AttemptID ||
		strconv.FormatUint(rec.Owner.Revision, 10) != claim.Revision || hex.EncodeToString(rec.Owner.Digest[:]) != claim.PlanSHA256 {
		return ErrNativeGREUnready
	}
	return nil
}

func (e *Executor) inventoryOwnerDeadline(ctx context.Context, claim NativeGREManagedClaim) (time.Time, error) {
	slot := Slot{Namespace: e.local.Namespace, NodeID: e.local.NodeID, LinkID: claim.LinkID}
	unlock, err := e.journal.Lock(ctx, slot)
	if err != nil {
		return time.Time{}, ErrNativeGREUnready
	}
	defer unlock()

	record, err := e.loadInventory(ctx, slot)
	if err != nil || !e.now().Before(record.ValidUntil) ||
		record.Owner.Generation != e.local.Generation || record.Owner.AttemptID != claim.AttemptID ||
		strconv.FormatUint(record.Owner.Revision, 10) != claim.Revision ||
		hex.EncodeToString(record.Owner.Digest[:]) != claim.PlanSHA256 {
		return time.Time{}, ErrNativeGREUnready
	}
	if claim.ActiveUntil != nil {
		cutoff := record.ValidUntil.UTC().Truncate(time.Second)
		if record.Phase != Active || !claim.ActiveUntil.Equal(cutoff) || !record.ProbeFence.valid() || record.ProbeSHA == ([32]byte{}) || !e.now().Before(cutoff) {
			return time.Time{}, ErrNativeGREUnready
		}
		return cutoff, nil
	}
	switch record.Phase {
	case Prepared, Opening, Active:
		return record.ValidUntil, nil
	default:
		return time.Time{}, ErrNativeGREUnready
	}
}

// A diagnostic request must not trigger installation-wide recovery.
// Operational commands still use Executor.load and the ordinary loss hook.
func (e *Executor) loadInventory(ctx context.Context, slot Slot) (Record, error) {
	if reader, ok := e.journal.(interface {
		inspectRecord(context.Context, Slot) (Record, error)
	}); ok {
		return reader.inspectRecord(ctx, slot)
	}
	return e.load(ctx, slot)
}
