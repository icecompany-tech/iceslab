package cascades

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

// AllocateDirectionTags returns fresh monotonic tags. Existing tags are never
// reused, which keeps already-issued client UUIDs bound to their old direction.
func AllocateDirectionTags(next int, existing map[int]struct{}, count int) ([]int, int, error) {
	if next < 1 {
		next = 1
	}
	if count < 0 {
		return nil, next, fmt.Errorf("negative direction count")
	}
	used := make(map[int]struct{}, len(existing)+count)
	for tag := range existing {
		used[tag] = struct{}{}
	}
	out := make([]int, 0, count)
	for len(out) < count {
		if next > 255 {
			return nil, next, fmt.Errorf("direction tag range exhausted")
		}
		if _, ok := used[next]; ok {
			next++
			continue
		}
		out = append(out, next)
		used[next] = struct{}{}
		next++
	}
	return out, next, nil
}

// BasicGates validates persisted topology and agent capability facts.
type BasicGates struct{}

func (BasicGates) Validate(ctx context.Context, tx cascadeTx, req TopologyMaterialRequest) error {
	ports, err := plannedReceivingSockets(req)
	if err != nil {
		return err
	}
	nodes := topologyMembers(req)
	q := sqlcgen.New(tx)
	if len(nodes) == 0 {
		return fmt.Errorf("%w: topology has no nodes", ErrInvalidWrite)
	}
	outboundIDs := directionOutbounds(req)
	outboundTypes, err := lockDirectionOutbounds(ctx, tx, outboundIDs)
	if err != nil {
		return err
	}
	if err := lockCascadeNodes(ctx, q, nodes); err != nil {
		return err
	}
	if err := checkOutboundTypes(outboundIDs, outboundTypes); err != nil {
		return err
	}
	facts, err := fleet.NewNodes(tx).CascadeCapabilities(ctx, nodes)
	if err != nil {
		return fmt.Errorf("read cascade capabilities: %w", err)
	}
	capabilities := cascadeCapabilities(facts)
	if err := capabilities.checkEntryAndExits(req, len(outboundIDs) != 0); err != nil {
		return err
	}
	if err := checkBindingSockets(ctx, q, ports); err != nil {
		return err
	}
	if err := capabilities.checkLegs(req); err != nil {
		return err
	}
	if err := checkEntryPolicy(ctx, q, req.EntryPolicyID); err != nil {
		return err
	}
	if GREProductionAdmitted {
		legs, err := planLegs(req.Positions, req.DirectionPlans)
		if err != nil {
			return err
		}
		if verifiedGRESS2022(req, legs) {
			if req.EntryPolicyID != nil {
				return greEntryPolicyRefusal(map[string]any{"underlay": "gre"})
			}
			if req.Enabled {
				if err := checkGREActivation(ctx, tx, q, req, legs[0]); err != nil {
					return err
				}
			}
		}
	}
	if req.Enabled {
		return checkCascadeExclusivity(ctx, q, req.CascadeID, nodes)
	}
	return nil
}

func lockDirectionOutbounds(ctx context.Context, tx cascadeTx, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	// The Routing writer locks the outbound before enqueuing pushes for its
	// nodes. Take the outbound locks first here as well.
	outboundTypes, err := routing.LockOutboundTypes(ctx, tx, ids)
	if err != nil {
		return nil, fmt.Errorf("check cascade outbounds: %w", err)
	}
	return outboundTypes, nil
}

func lockCascadeNodes(ctx context.Context, q *sqlcgen.Queries, nodes []uuid.UUID) error {
	found, err := q.LockCascadeNodes(ctx, nodes)
	if err != nil {
		return fmt.Errorf("check cascade nodes: %w", err)
	}
	if len(found) != len(nodes) {
		return fmt.Errorf("%w: cascade references missing or deleted node", ErrInvalidWrite)
	}
	return nil
}

type EntryPolicyNotFoundError struct{ PolicyID uuid.UUID }

func (e *EntryPolicyNotFoundError) Error() string {
	return fmt.Sprintf("route policy %s does not exist, so it cannot be this cascade's entry policy", e.PolicyID)
}

func checkEntryPolicy(ctx context.Context, q *sqlcgen.Queries, policy *uuid.UUID) error {
	if policy == nil {
		return nil
	}
	if _, err := q.LockCascadeEntryPolicy(ctx, *policy); err != nil {
		if cascadeNoRows(err) {
			return &EntryPolicyNotFoundError{PolicyID: *policy}
		}
		return fmt.Errorf("check cascade entry policy: %w", err)
	}
	return nil
}

type NodeInOtherCascadeError struct {
	NodeID, CascadeID     uuid.UUID
	NodeName, CascadeName string
}

func (e *NodeInOtherCascadeError) Error() string {
	return fmt.Sprintf("node %q is already in the enabled cascade %q", e.NodeName, e.CascadeName)
}

// Lock the affected nodes before checking ownership. At Read Committed this
// separate statement sees a competing cascade committed while the locks waited.
func checkCascadeExclusivity(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, nodes []uuid.UUID) error {
	row, err := q.ConflictingCascadeMembership(ctx, sqlcgen.ConflictingCascadeMembershipParams{CascadeID: id, NodeIds: nodes})
	if cascadeNoRows(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check cascade ownership: %w", err)
	}
	return &NodeInOtherCascadeError{NodeID: row.NodeID, NodeName: row.NodeName, CascadeID: row.CascadeID, CascadeName: row.CascadeName}
}

type receivingSocket struct {
	node      uuid.UUID
	port      int32
	transport string
}

type BindingPortConflict struct {
	NodeID      uuid.UUID
	NodeName    string
	Port        int32
	Transport   string
	ProfileName string
}

type LinkPortInUseError struct{ Conflicts []BindingPortConflict }

func (e *LinkPortInUseError) Error() string {
	items := make([]string, 0, len(e.Conflicts))
	for _, conflict := range e.Conflicts {
		items = append(items, fmt.Sprintf("node %q port %d/%s (profile %q)", conflict.NodeName, conflict.Port, strings.ToUpper(conflict.Transport), conflict.ProfileName))
	}
	return "cascade link ports already held by profiles: " + strings.Join(items, "; ")
}

func plannedReceivingSockets(req TopologyMaterialRequest) (map[receivingSocket]struct{}, error) {
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return nil, err
	}
	legacy, err := planLegacyLegs(req.Mode, req.Hops)
	if err != nil {
		return nil, err
	}
	sockets := make(map[receivingSocket]struct{})
	reserve := func(node uuid.UUID, port int, cell string) {
		// LINK_CELL_TRANSPORTS: SS2022 listens on both transports.
		if cell == "vless" || cell == "shadowsocks" {
			sockets[receivingSocket{node, int32(port), "tcp"}] = struct{}{}
		}
		if cell != "vless" {
			sockets[receivingSocket{node, int32(port), "udp"}] = struct{}{}
		}
	}
	for _, leg := range legs {
		reserve(leg.key.pair.to, leg.port, leg.cell)
	}
	for _, leg := range legacy {
		reserve(leg.pair.to, leg.port, leg.cell)
	}
	return sockets, nil
}

func checkTunnelBindingSockets(ctx context.Context, q *sqlcgen.Queries, tunnels []TunnelMaterial) error {
	sockets := make(map[receivingSocket]struct{}, len(tunnels))
	for _, tunnel := range tunnels {
		sockets[receivingSocket{tunnel.ToNodeID, int32(tunnel.Port), "udp"}] = struct{}{}
	}
	return checkBindingSockets(ctx, q, sockets)
}

func checkBindingSockets(ctx context.Context, q *sqlcgen.Queries, wanted map[receivingSocket]struct{}) error {
	if len(wanted) == 0 {
		return nil
	}
	nodes, ports := make([]uuid.UUID, 0, len(wanted)), make([]int32, 0, len(wanted))
	for socket := range wanted {
		nodes, ports = append(nodes, socket.node), append(ports, socket.port)
	}
	rows, err := q.CascadeBindingPortClaims(ctx, sqlcgen.CascadeBindingPortClaimsParams{NodeIds: nodes, Ports: ports})
	if err != nil {
		return fmt.Errorf("check cascade receiving ports: %w", err)
	}
	var conflicts []BindingPortConflict
	for _, row := range rows {
		if _, matches := wanted[receivingSocket{row.NodeID, row.Port, row.Transport}]; matches {
			conflicts = append(conflicts, BindingPortConflict(row))
		}
	}
	if len(conflicts) != 0 {
		return &LinkPortInUseError{Conflicts: conflicts}
	}
	return nil
}
