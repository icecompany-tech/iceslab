package nativegre

import (
	"context"
	"net/netip"
	"slices"
)

// Validate local prerequisites inside the independent path authority's
// exclusive lease. A successful lookup says nothing about reachability of
// the other endpoint. It never substitutes for the closed-path probes.
func checkKernelPath(ctx context.Context, p NetlinkPlan, tunnelIndex int) error {
	return checkKernelPathWith(ctx, p, tunnelIndex, readKernelUnderlay, checkGREForwarding)
}

type underlayLookup func(context.Context, uint64, netip.Addr, netip.Addr, int) (Underlay, error)
type forwardingLookup func(context.Context, uint64, []int, bool) error

func checkKernelPathWith(ctx context.Context, p NetlinkPlan, tunnelIndex int, lookup underlayLookup, forwarding forwardingLookup) error {
	ns, t := p.Owner.Namespace, p.Tunnel
	if ns == 0 || t.UnderlayIndex <= 0 || tunnelIndex < 0 || t.UnderlayIndex == tunnelIndex {
		return ErrNativeGREInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := lookup(ctx, ns, t.LocalOuter, t.RemoteOuter, t.UnderlayIndex)
	if err != nil {
		return err
	}
	if path.Interface != t.UnderlayIndex || path.Source != t.LocalOuter || path.Peer != t.RemoteOuter || path.MTU < t.MTU+nativeGREIPv4KeyedOverhead {
		return greConflict("observed GRE underlay no longer matches the authorized projection")
	}
	indices := []int{t.UnderlayIndex}
	for _, rule := range p.Rules {
		if rule.Ingress.Local {
			continue
		}
		idx := rule.Ingress.Interface
		if idx <= 0 || idx == tunnelIndex {
			return ErrNativeGREConflict
		}
		if !slices.Contains(indices, idx) {
			indices = append(indices, idx)
		}
	}
	if tunnelIndex != 0 {
		indices = append(indices, tunnelIndex)
	}
	if err := forwarding(ctx, ns, indices, tunnelIndex == 0); err != nil {
		return err
	}
	return ctx.Err()
}
