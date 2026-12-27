package nativegre

import (
	"context"
	"reflect"
	"time"
)

// CheckLinuxInventoryOwner verifies an installed drawing independently of
// the journal. The caller supplies its own trusted, previously compiled
// drawing. Never call this while holding the RPDB authority lock. This check
// does not grant access or subtract matching values from other kernel rows.
func CheckLinuxInventoryOwner(ctx context.Context, routes *LinuxRPDB, fence *LinuxNFTFence, drawing Drawing, phase Phase) error {
	return checkLinuxInventoryOwner(ctx, routes, fence, drawing, phase, inventoryWitness{})
}

func checkLinuxInventoryOwner(ctx context.Context, routes *LinuxRPDB, fence *LinuxNFTFence, drawing Drawing, phase Phase, expected inventoryWitness) error {
	if routes == nil || fence == nil || routes.id != fence.id || routes.local != fence.local ||
		(phase != Prepared && phase != Active) || !coherentInventoryDrawing(drawing) {
		return ErrNativeGREInvalid
	}
	plan := cloneNFTPlan(drawing.Fence)
	if plan.Owner.Generation != routes.local.Generation || !fence.validPlan(plan) {
		return ErrNativeGREConflict
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Don't hold the nft mutex across authority acquisition. The authority
	// can itself require a read of the guard table. Recheck after RTNL and
	// refuse a replaced table or interface even with identical values.
	before, err := fence.inventoryWitness(ctx, plan, phase)
	if err != nil {
		return err
	}
	if expected != (inventoryWitness{}) && before != expected {
		return ErrNativeGREConflict
	}
	if err := routes.CheckOwnedRoutes(ctx, drawing.Netlink, before.index); err != nil {
		return err
	}
	after, err := fence.inventoryWitness(ctx, plan, phase)
	if err != nil {
		return err
	}
	if before != after {
		return ErrNativeGREConflict
	}
	return ctx.Err()
}

func coherentInventoryDrawing(d Drawing) bool {
	n, p := d.Netlink, d.Fence
	if n.Owner != p.Owner || n.Tunnel != p.Tunnel || len(n.Rules) != len(p.Policies) {
		return false
	}
	for i, policy := range p.Policies {
		rule := n.Rules[i]
		if p.Side == EntrySide {
			if rule.From != policy.Source || rule.Ingress != policy.Origin {
				return false
			}
		} else if rule.To != policy.Source || rule.Ingress != (SelectorOrigin{Interface: p.ExitUplink}) {
			return false
		}
	}
	return true
}

type inventoryWitness struct {
	handle uint64
	index  int
}

func (f *LinuxNFTFence) inventoryWitness(ctx context.Context, plan FencePlan, phase Phase) (inventoryWitness, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var empty inventoryWitness
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	snap, err := f.lookup(ctx, plan.Owner.Slot)
	if err != nil {
		return empty, err
	}
	c := snap.capsule
	if snap.handle == 0 || !reflect.DeepEqual(c.Plan, plan) {
		return empty, ErrNativeGREConflict
	}
	index, err := f.link(ctx, plan.Owner, plan.Tunnel)
	if err != nil || index <= 0 {
		return empty, ErrNativeGREConflict
	}
	now := f.now()
	if !now.Before(plan.ValidUntil) || plan.ValidUntil.Sub(now) > NativeGRELifetime {
		return empty, ErrNativeGREUnready
	}
	if phase == Prepared {
		if c.State != nftStaged || snap.lease {
			return empty, ErrNativeGREUnready
		}
	} else if c.State != nftOpened || !snap.lease || c.IfIndex != index || !now.Before(c.Cutoff) {
		return empty, ErrNativeGREUnready
	}
	return inventoryWitness{snap.handle, index}, nil
}
