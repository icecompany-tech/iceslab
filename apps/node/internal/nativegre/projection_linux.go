package nativegre

import "github.com/google/uuid"

// validateLinuxProjection checks the shape of a persisted local projection.
// Its caller must compare the full owner with the journal record. The RPDB
// backend separately checks the actual tunnel ifindex before kernel access.
func validateLinuxProjection(plan NetlinkPlan) error {
	owner := plan.Owner
	if owner.Namespace == 0 || owner.NodeID == uuid.Nil || !validOwner(owner.Slot, owner) ||
		!validGRETunnel(owner, plan.Tunnel) || len(plan.Rules) > nativeGREMaxPolicies {
		return ErrNativeGREInvalid
	}

	// At most one index per rule plus the underlay is occupied in the
	// projection, so a positive free index exists within this bounded range.
	used := make(map[int]bool, len(plan.Rules)+1)
	used[plan.Tunnel.UnderlayIndex] = true
	for _, rule := range plan.Rules {
		used[rule.Ingress.Interface] = true
	}
	index := 1
	for used[index] {
		index++
	}
	if _, err := validateRPDBPlan(plan, index); err != nil {
		return err
	}

	// appendProjection writes one forwarding route followed by one terminal
	// route for each rule, with the same exit uplink for all exit selectors.
	for i, rule := range plan.Rules {
		dest := defaultIPv4
		if owner.Side == ExitSide {
			dest = rule.To
			if rule.Ingress.Interface != plan.Rules[0].Ingress.Interface {
				return ErrNativeGREInvalid
			}
		}
		forward := Route{Table: rule.Table, Destination: dest, Kind: TunnelRoute, Via: plan.Tunnel.RemoteInner, Metric: 10}
		terminal := Route{Table: rule.Table, Destination: defaultIPv4, Kind: UnreachableRoute, Metric: 32760}
		if plan.Routes[2*i] != forward || plan.Routes[2*i+1] != terminal {
			return ErrNativeGREInvalid
		}
	}
	return nil
}
