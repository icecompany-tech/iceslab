package nativegre

import (
	"context"
	"slices"
)

type ProjectionAction uint8

const (
	ProjectionPrepare ProjectionAction = iota + 1
	ProjectionCheck
	ProjectionRemove
)

// LinuxPathAuthority provides local, independent evidence. Acquire must
// exclude other namespace writers until release, revalidate the observation
// token for Prepare and verify the plan's closed fence for Prepare/Remove.
// The link and routing guards run inside this window. They must not wait
// on this executor's journal or reacquire the same exclusive lease.
type LinuxPathAuthority interface {
	ObservePath(context.Context, Endpoint, JournalIdentity, Owner, NativeGREPlan) (Observation, error)
	AcquireProjection(context.Context, Endpoint, JournalIdentity, NetlinkPlan, ProjectionAction, string) (func(), error)
}

// LinuxNetlink stages the link before the routes. Removal reverses that
// order and requires the exact projection persisted before the first write.
type LinuxNetlink struct {
	links     *LinuxGRELink
	routes    *LinuxRPDB
	path      LinuxPathAuthority
	checkPath func(context.Context, NetlinkPlan, int) error
}

var _ NetlinkBackend = (*LinuxNetlink)(nil)
var _ projectionRemover = (*LinuxNetlink)(nil)

func NewLinuxNetlink(links *LinuxGRELink, routes *LinuxRPDB, path LinuxPathAuthority) (*LinuxNetlink, error) {
	if links == nil || routes == nil || path == nil || !links.id.valid() || links.id != routes.id || links.local != routes.local || links.authority == nil || routes.authority == nil {
		return nil, ErrNativeGREInvalid
	}
	return &LinuxNetlink{links: links, routes: routes, path: path, checkPath: checkKernelPath}, nil
}

func (b *LinuxNetlink) Observe(ctx context.Context, owner Owner, plan NativeGREPlan) (Observation, error) {
	local := b.links.local
	expected, _, _, _, err := drawingIdentity(plan, Observation{Namespace: local.Namespace, Generation: local.Generation, Claims: NativeGRELocalResources{NodeID: local.NodeID}})
	if err != nil || !validOwner(expected.Slot, owner) || owner != expected {
		return Observation{}, ErrNativeGREConflict
	}
	if err := ctx.Err(); err != nil {
		return Observation{}, err
	}
	plan.Policies = slices.Clone(plan.Policies)
	obs, err := b.path.ObservePath(ctx, local, b.links.id, owner, plan)
	if err != nil {
		return Observation{}, err
	}
	if obs.Namespace != local.Namespace || obs.Generation != local.Generation || obs.Claims.NodeID != local.NodeID || obs.Token == "" {
		return Observation{}, ErrNativeGREUnready
	}
	return obs, nil
}

func (b *LinuxNetlink) withProjection(ctx context.Context, plan NetlinkPlan, action ProjectionAction, token string, run func(NetlinkPlan) error) error {
	local, id := b.links.local, b.links.id
	if !id.contains(plan.Owner.Slot) || action != ProjectionRemove && plan.Owner.Generation != local.Generation || action == ProjectionPrepare && token == "" {
		return ErrNativeGREInvalid
	}
	if err := validateLinuxProjection(plan); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	plan = cloneRPDBPlan(plan)
	release, err := b.path.AcquireProjection(ctx, local, id, cloneRPDBPlan(plan), action, token)
	if err != nil {
		return err
	}
	if release == nil {
		return ErrNativeGREUnready
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	return run(plan)
}

func (b *LinuxNetlink) PrepareOwned(ctx context.Context, plan NetlinkPlan, token string) error {
	return b.prepareProjection(ctx, plan, token, nil)
}

func (b *LinuxNetlink) PrepareWithIntent(ctx context.Context, plan NetlinkPlan, token string, persist func(context.Context, string) error) error {
	if persist == nil {
		return ErrNativeGREInvalid
	}
	return b.prepareProjection(ctx, plan, token, persist)
}

func (b *LinuxNetlink) prepareProjection(ctx context.Context, plan NetlinkPlan, token string, persist func(context.Context, string) error) error {
	return b.withProjection(ctx, plan, ProjectionPrepare, token, func(p NetlinkPlan) error {
		index, err := b.links.prepareLinkChecked(ctx, p.Owner, p.Tunnel, func(locked context.Context, idx int) error {
			return b.checkPath(locked, p, idx)
		})
		if err != nil {
			return err
		}
		if err := b.checkPath(ctx, p, index); err != nil {
			return err
		}
		return b.routes.run(ctx, p, index, RPDBPrepare, persist)
	})
}

func (b *LinuxNetlink) CheckOwned(ctx context.Context, plan NetlinkPlan) error {
	return b.withProjection(ctx, plan, ProjectionCheck, "", func(p NetlinkPlan) error {
		b.routes.mu.Lock()
		index := 0
		if claim := b.routes.owned[p.Owner.Slot]; claim != nil && claim.plan.Owner == p.Owner {
			index = claim.index
		}
		b.routes.mu.Unlock()
		if index <= 0 {
			return ErrNativeGREConflict
		}
		if err := b.checkPath(ctx, p, index); err != nil {
			return err
		}
		return b.routes.CheckOwnedRoutes(ctx, p, index)
	})
}

// An owner alone cannot identify policy tables or rule priorities.
func (*LinuxNetlink) RemoveOwned(context.Context, Owner) error { return ErrNativeGREConflict }

func (b *LinuxNetlink) RouteReceipt(p NetlinkPlan) (string, error) {
	return b.routes.RouteReceipt(p)
}

func (b *LinuxNetlink) RemoveWithReceipt(ctx context.Context, plan NetlinkPlan, raw string) error {
	if err := validateRouteReceipt(plan, raw); err != nil {
		return err
	}
	return b.removeProjection(ctx, plan, raw, false)
}

func (b *LinuxNetlink) RemoveProjection(ctx context.Context, plan NetlinkPlan) error {
	return b.removeProjection(ctx, plan, "", false)
}

func (b *LinuxNetlink) RemoveWithIntent(ctx context.Context, plan NetlinkPlan, raw string) error {
	if err := validateRouteReceipt(plan, raw); err != nil {
		return err
	}
	return b.removeProjection(ctx, plan, raw, true)
}

func (b *LinuxNetlink) removeProjection(ctx context.Context, plan NetlinkPlan, receipt string, intent bool) error {
	return b.withProjection(ctx, plan, ProjectionRemove, "", func(p NetlinkPlan) error {
		var err error
		if intent {
			err = b.routes.RemoveWithIntent(ctx, p, receipt)
		} else if receipt == "" {
			err = b.routes.RemoveRecordedRoutes(ctx, p)
		} else {
			err = b.routes.RemoveWithReceipt(ctx, p, receipt)
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return b.links.RemoveOwnedLink(ctx, p.Owner, p.Tunnel)
	})
}
