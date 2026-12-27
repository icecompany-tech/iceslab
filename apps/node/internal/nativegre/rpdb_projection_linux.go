package nativegre

import (
	"context"
	"slices"
	"time"
)

// RemoveRecordedRoutes uses process-local receipts when available. A
// recovered projection without receipts can only prove its scope is empty.
func (b *LinuxRPDB) RemoveRecordedRoutes(ctx context.Context, plan NetlinkPlan) error {
	if err := validateLinuxProjection(plan); err != nil {
		return err
	}
	if b == nil || !b.id.contains(plan.Owner.Slot) {
		return ErrNativeGREInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	plan = cloneRPDBPlan(plan)
	b.mu.Lock()
	claim, recorded := b.owned[plan.Owner.Slot]
	index := 0
	if recorded {
		if claim == nil || claim.index <= 0 || claim.plan.Owner != plan.Owner || claim.plan.Tunnel != plan.Tunnel ||
			!slices.Equal(claim.plan.Rules, plan.Rules) || !slices.Equal(claim.plan.Routes, plan.Routes) {
			b.mu.Unlock()
			return greConflict("recorded RPDB projection does not match the acknowledged allocation")
		}
		index = claim.index
	}
	b.mu.Unlock()
	if recorded {
		return b.RemoveOwnedRoutes(ctx, plan, index)
	}
	return b.checkRecordedRoutesAbsent(ctx, plan)
}

func (b *LinuxRPDB) checkRecordedRoutesAbsent(ctx context.Context, plan NetlinkPlan) error {
	scope := rpdbScope{tables: make(map[uint32]bool, len(plan.Rules)), priorities: make(map[uint32]bool, len(plan.Rules))}
	for _, rule := range plan.Rules {
		scope.tables[rule.Table] = true
		scope.priorities[rule.Priority] = true
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The authority must protect the closed scope without relying on a
	// tunnel index. A synthetic index is only used for shape validation.
	release, err := b.authority(ctx, b.local, b.id, cloneRPDBPlan(plan), 0, RPDBCheckAbsent)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrNativeGREUnready
	}
	defer release()

	b.mu.Lock()
	defer b.mu.Unlock()
	if _, recorded := b.owned[plan.Owner.Slot]; recorded {
		return greConflict("RPDB receipt appeared during absence check")
	}
	for _, other := range b.owned {
		if other == nil || scope.overlaps(other.scope) {
			return greConflict("recorded RPDB scope is already reserved")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := b.open(ctx, b.local.Namespace)
	if err != nil {
		return err
	}
	defer r.close()
	rows, err := r.inventory(ctx, scope)
	if err != nil {
		return err
	}
	if len(rows) != 0 {
		return greConflict("recorded RPDB scope contains unacknowledged objects")
	}
	return ctx.Err()
}
