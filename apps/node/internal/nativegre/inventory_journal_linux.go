package nativegre

import (
	"context"
	"time"
)

// CheckInventoryOwner corroborates a previously compiled local drawing
// against both the running installation's journal and the physical objects.
// This observation is not an authorization to open, renew or remove them.
func (r *RecoveredExecutor) CheckInventoryOwner(ctx context.Context, routes *LinuxRPDB, d Drawing, phase Phase) error {
	return r.checkInventoryOwner(ctx, routes, d, phase, inventoryWitness{})
}

func (r *RecoveredExecutor) checkInventoryOwner(ctx context.Context, routes *LinuxRPDB, d Drawing, phase Phase, expected inventoryWitness) error {
	if r == nil || r.Executor == nil || r.journal == nil || routes == nil ||
		r.Executor.journal != r.journal || r.Executor.now == nil ||
		r.journal.id != routes.id || r.Executor.local != routes.local ||
		(phase != Prepared && phase != Active) {
		return ErrNativeGREUnready
	}
	fence, ok := r.fence.(*LinuxNFTFence)
	if !ok || fence == nil || r.Executor.fence != fence {
		return ErrNativeGREUnready
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	d.Fence = cloneNFTPlan(d.Fence)
	d.Netlink = cloneRPDBPlan(d.Netlink)
	before, err := r.inventoryRecord(ctx, d.Fence, phase)
	if err != nil {
		return err
	}
	if before.Projection != "" {
		raw, err := encodeProjection(d.Netlink)
		if err != nil || raw != before.Projection {
			return ErrNativeGREConflict
		}
	}
	// Do not hold the single file-journal gate during RPDB authority
	// acquisition. The journal cannot return from Closing to the same live
	// owner. Reject any transition or change of probe evidence across reads.
	if err := checkLinuxInventoryOwner(ctx, routes, fence, d, phase, expected); err != nil {
		return err
	}
	if backend, ok := r.Executor.netlink.(receiptBackend); ok {
		raw, err := backend.RouteReceipt(d.Netlink)
		if err != nil || raw == "" || raw != before.RouteACK {
			return ErrNativeGREConflict
		}
	}
	after, err := r.inventoryRecord(ctx, d.Fence, phase)
	if err != nil {
		return err
	}
	if before != after {
		return ErrNativeGREConflict
	}
	return ctx.Err()
}

func (r *RecoveredExecutor) inventoryRecord(ctx context.Context, plan FencePlan, phase Phase) (Record, error) {
	slot := plan.Owner.Slot
	unlock, err := r.journal.Lock(ctx, slot)
	if err != nil {
		return Record{}, err
	}
	defer unlock()
	rec, err := r.Executor.loadInventory(ctx, slot)
	if err != nil {
		return Record{}, err
	}
	if !validJournalRecord(slot, rec) || rec.Owner != plan.Owner || rec.Owner.Generation != r.Executor.local.Generation ||
		rec.Phase != phase || !rec.ValidUntil.Equal(plan.ValidUntil) {
		return Record{}, ErrNativeGREConflict
	}
	now := r.Executor.now()
	if !now.Before(rec.ValidUntil) || rec.ValidUntil.Sub(now) > NativeGRELifetime {
		return Record{}, ErrNativeGREUnready
	}
	return rec, nil
}

func (j *fileJournal) inspectRecord(ctx context.Context, slot Slot) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if !j.id.contains(slot) || j.head == [32]byte{} {
		return Record{}, ErrJournalUnavailable
	}
	snap, err := j.readValidated()
	if err != nil {
		return Record{}, err
	}
	i, ok := journalPosition(snap.Records, slot.LinkID)
	if !ok {
		return Record{}, ErrNativeGREUnready
	}
	return snap.Records[i], nil
}
