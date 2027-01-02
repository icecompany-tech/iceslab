package nativegre

import (
	"context"
	"errors"
	"reflect"
	"time"
)

// CheckProbeFence confirms the currently acknowledged, closed drawing
// without taking a journal or RPDB authority lock or changing kernel state.
func (f *LinuxNFTFence) CheckProbeFence(ctx context.Context, d Drawing) (ProbeWitness, error) {
	if f == nil || f.driver == nil || f.link == nil || f.now == nil || !coherentInventoryDrawing(d) {
		return ProbeWitness{}, ErrNativeGREInvalid
	}
	if err := validateLinuxProjection(d.Netlink); err != nil {
		return ProbeWitness{}, err
	}
	plan := cloneNFTPlan(d.Fence)
	if !f.validPlan(plan) || plan.Owner.Generation != f.local.Generation {
		return ProbeWitness{}, ErrNativeGREInvalid
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return ProbeWitness{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return ProbeWitness{}, err
	}
	if now := f.now(); !now.Before(plan.ValidUntil) || plan.ValidUntil.Sub(now) > NativeGRELifetime {
		return ProbeWitness{}, ErrNativeGREUnready
	}
	slot := plan.Owner.Slot
	receipt, ok := f.receipts[slot]
	if !ok || receipt.handle == 0 || receipt.capsule.State != nftStaged || receipt.lease ||
		!reflect.DeepEqual(receipt.capsule.Plan, plan) {
		return ProbeWitness{}, ErrNativeGREConflict
	}
	current, err := f.lookup(ctx, slot)
	if err != nil {
		return ProbeWitness{}, err
	}
	if !reflect.DeepEqual(current, receipt) {
		return ProbeWitness{}, ErrNativeGREConflict
	}

	index, err := f.link(ctx, plan.Owner, plan.Tunnel)
	if err != nil {
		return ProbeWitness{}, errors.Join(ErrNativeGREUnready, err)
	}
	if _, err := validateRPDBPlan(d.Netlink, index); err != nil {
		return ProbeWitness{}, err
	}
	named, err := f.driver.InterfaceIndex(ctx, plan.Tunnel.Name)
	if err != nil || named != index {
		return ProbeWitness{}, errors.Join(ErrNativeGREUnready, err)
	}
	// The writer lock covers this process. A second live read also detects
	// table changes visible while the tunnel was being verified.
	confirmed, err := f.lookup(ctx, slot)
	if err != nil {
		return ProbeWitness{}, err
	}
	if !reflect.DeepEqual(confirmed, receipt) {
		return ProbeWitness{}, ErrNativeGREConflict
	}
	if err := ctx.Err(); err != nil {
		return ProbeWitness{}, err
	}
	if now := f.now(); !now.Before(plan.ValidUntil) || plan.ValidUntil.Sub(now) > NativeGRELifetime {
		return ProbeWitness{}, ErrNativeGREUnready
	}
	return ProbeWitness{TableHandle: receipt.handle, InterfaceIndex: index}, nil
}
