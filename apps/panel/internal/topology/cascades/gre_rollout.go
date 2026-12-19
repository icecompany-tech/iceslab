package cascades

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

// GREProductionAdmitted is the single rollout gate for API, worker and UI.
// Change it only after the release's independent Linux/agent acceptance.
const GREProductionAdmitted = true

func verifiedGREPair(req TopologyMaterialRequest, legs []legPlan) bool {
	return req.Mode == "chain" && len(legs) == 1 && legs[0].greMTU > 0 &&
		validGREProtocol(legs[0].cell) && len(req.Positions) == 1 && len(req.DirectionPlans) == 1 &&
		req.DirectionPlans[0].Input.OutboundID == nil
}

// NodeCanApplyGRE checks the reported engine and GRE capability for R1.
func NodeCanApplyGRE(f fleet.CascadeCapability) bool {
	return f.GRETunnelV1 && f.GREApplyV1 && f.GRERenewalV1 && (f.ChainEngine == "singbox" || f.ChainEngine == "sing-box") &&
		slices.Contains(f.Engines, "singbox")
}

func validGREProtocol(protocol string) bool {
	switch protocol {
	case "shadowsocks", "vless", "hy2", "tuic":
		return true
	default:
		return false
	}
}

func grePairCanApply(f map[uuid.UUID]fleet.CascadeCapability, pair nodePair, protocol string) bool {
	left, right := f[pair.from], f[pair.to]
	return validGREProtocol(protocol) && NodeCanApplyGRE(left) && NodeCanApplyGRE(right) &&
		(protocol == "shadowsocks" || left.GREMultiProtocolV1 && right.GREMultiProtocolV1)
}

func greOuterAddr(value string) (netip.Addr, bool) {
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	addr, err := netip.ParseAddr(value)
	return addr, err == nil && validGREOuter(addr)
}

// syncTopologyGRE records desired GRE allocations alongside the topology and
// inbound jobs. The worker obtains live generations after this commit.
func syncTopologyGRE(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, req TopologyMaterialRequest, previous *Parts) error {
	if !GREProductionAdmitted {
		return nil
	}
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return err
	}
	if !req.Enabled {
		if err := q.WithdrawCascadeGRE(ctx, req.CascadeID); err != nil {
			return fmt.Errorf("withdraw disabled GRE cascade: %w", err)
		}
		return nil
	}
	if !verifiedGREPair(req, legs) {
		peers, err := planGREPairs(legs)
		if err != nil {
			return err
		}
		if err := refuseGREApply(peers); err != nil {
			return err
		}
		if err := q.WithdrawCascadeGRE(ctx, req.CascadeID); err != nil {
			return fmt.Errorf("withdraw replaced GRE cascade: %w", err)
		}
		return nil
	}
	l := legs[0]
	pair := l.key.pair
	addrs, err := fleet.NewNodes(tx).LiveAddresses(ctx, []uuid.UUID{pair.from, pair.to})
	if err != nil {
		return fmt.Errorf("read GRE outer addresses: %w", err)
	}
	a, aOK := greOuterAddr(addrs[pair.from])
	b, bOK := greOuterAddr(addrs[pair.to])
	intent := GREPairIntent{From: pair.from, To: pair.to, FromOuter: a, ToOuter: b, MTU: l.greMTU}
	if !aOK || !bOK || !validGREIntent(intent) {
		return capabilityRefusal(409, "GRE_OUTER_ADDRESS_UNAVAILABLE", "GRE needs two distinct configured IPv4 addresses.",
			map[string]any{"underlay": "gre", "fromNodeId": pair.from, "toNodeId": pair.to})
	}
	saved, err := NewDBStore(tx).GREAllocations(ctx, req.CascadeID)
	if err != nil {
		return err
	}
	var revise nodePair
	if previous != nil {
		// The old lease is for the previous listener, even when the tunnel
		// addresses, pair and MTU remain the same.
		old, err := plannedGRELeg(*previous, l.key)
		if err != nil && !errors.Is(err, ErrGREMaterialChanged) {
			return err
		}
		if err != nil || old.cell != l.cell || old.port != l.port {
			revise = pair
		}
	}
	return syncGREPairs(ctx, q, req.CascadeID, saved, []GREPairIntent{intent}, map[nodePair]GREPairIntent{pair: intent}, revise)
}

func hasGRELeg(legs []legPlan) bool {
	return slices.ContainsFunc(legs, func(l legPlan) bool { return l.greMTU > 0 })
}

func reconcileEditedGRE(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, req TopologyMaterialRequest, previous Parts) error {
	if GREProductionAdmitted {
		return syncTopologyGRE(ctx, tx, q, req, &previous)
	}
	if err := q.WithdrawCascadeGRE(ctx, req.CascadeID); err != nil {
		return fmt.Errorf("withdraw replaced cascade GRE links: %w", err)
	}
	return nil
}

// stillDesiredGRE keeps removal retries from re-minting a retired topology.
// Read the current forwarding leg and compare the concrete material.
func stillDesiredGRE(ctx context.Context, tx cascadeTx, allocation GREAllocation) (bool, error) {
	store := NewDBStore(tx)
	cascade, err := store.queries.CascadeByID(ctx, allocation.CascadeID)
	if cascadeNoRows(err) || (err == nil && (!cascade.Enabled || cascade.Mode != "chain")) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read GRE renewal topology: %w", err)
	}
	snapshot, err := store.Parts(ctx, []uuid.UUID{allocation.CascadeID})
	if err != nil {
		return false, err
	}
	parts := snapshot[allocation.CascadeID]
	if len(parts.Links) != 1 || len(parts.Positions) != 1 || len(parts.Directions) != 1 {
		return false, nil
	}
	l := parts.Links[0]
	if l.FromNodeID != allocation.From || l.ToNodeID != allocation.To ||
		parts.Directions[0].OutboundID != nil {
		return false, nil
	}
	pair := nodePair{allocation.From, allocation.To}
	leg, err := plannedGRELeg(parts, legKey{pair: pair, tag: int(l.DirectionTag)})
	if errors.Is(err, ErrGREMaterialChanged) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if leg.greMTU != int(allocation.MTU) {
		return false, nil
	}
	if GREProductionAdmitted {
		// Squad grants add optional subscription variants. GRE delivery omits
		// those variants and keeps the existing ACL for the plain route.
		err := checkGRERequiredPolicies(ctx, store.queries, pair, materialString(parts.Positions[0].EntryProtocol), cascade.EntryPolicyID,
			map[string]any{"underlay": "gre", "fromNodeId": pair.from, "toNodeId": pair.to})
		var refusal *CapabilityError
		if errors.As(err, &refusal) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}
