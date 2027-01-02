package nativegre

import (
	"context"
	"encoding/json"
)

const maxProjectionBytes = 128 << 10

func encodeProjection(plan NetlinkPlan) (string, error) {
	raw, err := json.Marshal(plan)
	if err != nil || len(raw) > maxProjectionBytes {
		return "", ErrNativeGREInvalid
	}
	return string(raw), nil
}

func (r Record) decodeProjection() (NetlinkPlan, error) {
	var plan NetlinkPlan
	if r.Projection == "" || len(r.Projection) > maxProjectionBytes || json.Unmarshal([]byte(r.Projection), &plan) != nil || plan.Owner != r.Owner {
		return NetlinkPlan{}, ErrNativeGREConflict
	}
	raw, err := encodeProjection(plan)
	if err != nil || raw != r.Projection {
		return NetlinkPlan{}, ErrNativeGREConflict
	}
	return plan, nil
}

// The same coordinator digest cannot authorize a change in the local
// underlay or selector bindings discovered after Prepare.
func (e *Executor) checkRecorded(ctx context.Context, r Record, plan NetlinkPlan) error {
	if r.Projection != "" {
		raw, err := encodeProjection(plan)
		if err != nil || raw != r.Projection {
			return ErrNativeGREConflict
		}
	}
	if err := e.netlink.CheckOwned(ctx, plan); err != nil {
		return err
	}
	if r.Phase != Preparing {
		if backend, ok := e.netlink.(receiptBackend); ok {
			receipt, err := backend.RouteReceipt(plan)
			if err != nil {
				return err
			}
			if receipt == "" || receipt != r.RouteACK {
				return ErrNativeGREConflict
			}
		} else if r.RouteACK != "" {
			return ErrNativeGREConflict
		}
	}
	return nil
}

// A projection-aware backend must still independently verify physical
// ownership. Never retry its failure via a less specific cleanup method.
type receiptBackend interface {
	RouteReceipt(NetlinkPlan) (string, error)
	RemoveWithReceipt(context.Context, NetlinkPlan, string) error
}

// The intent is recorded after proving the routing scope empty, while
// still holding both namespace leases. It cannot authorize activation.
type intentBackend interface {
	receiptBackend
	PrepareWithIntent(context.Context, NetlinkPlan, string, func(context.Context, string) error) error
	RemoveWithIntent(context.Context, NetlinkPlan, string) error
}

func (e *Executor) prepareRoutes(ctx context.Context, p NetlinkPlan, token string, r *Record) error {
	backend, ok := e.netlink.(intentBackend)
	if !ok {
		return e.netlink.PrepareOwned(ctx, p, token)
	}
	err := backend.PrepareWithIntent(ctx, p, token, func(ctx context.Context, raw string) error {
		if r.RouteIntent != "" || raw == "" || len(raw) > 2048 {
			return ErrNativeGREConflict
		}
		pending := *r
		pending.RouteIntent = raw
		if err := e.journal.Store(ctx, p.Owner.Slot, pending); err != nil {
			return err
		}
		*r = pending
		return nil
	})
	if err == nil && r.RouteIntent == "" {
		return ErrNativeGREConflict
	}
	return err
}

type projectionRemover interface {
	RemoveProjection(context.Context, NetlinkPlan) error
}

func (e *Executor) removeRecorded(ctx context.Context, r Record) error {
	if r.RouteACK != "" {
		backend, ok := e.netlink.(receiptBackend)
		if !ok {
			return ErrNativeGREConflict
		}
		plan, err := r.decodeProjection()
		if err != nil {
			return err
		}
		return backend.RemoveWithReceipt(ctx, plan, r.RouteACK)
	}
	if r.RouteIntent != "" {
		backend, ok := e.netlink.(intentBackend)
		if !ok {
			return ErrNativeGREConflict
		}
		plan, err := r.decodeProjection()
		if err != nil {
			return err
		}
		return backend.RemoveWithIntent(ctx, plan, r.RouteIntent)
	}
	target, ok := e.netlink.(projectionRemover)
	if !ok {
		return e.netlink.RemoveOwned(ctx, r.Owner)
	}
	plan, err := r.decodeProjection()
	if err != nil {
		return err
	}
	return target.RemoveProjection(ctx, plan)
}
