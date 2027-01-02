package contract

import (
	"cmp"
	"context"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/jackc/pgx/v5"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/sqlcgen"
)

// RoutingReferences reads the topology facts needed in a routing edit's transaction.
type RoutingReferences struct{}

func (RoutingReferences) LivePolicyEntries(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	nodes, err := sqlcgen.New(tx).LivePolicyEntries(ctx)
	if err != nil {
		return nil, fmt.Errorf("live policy entries: %w", err)
	}
	return nodes, nil
}
func (RoutingReferences) PolicyHolders(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]routing.EntryPolicyHolder, error) {
	rows, err := sqlcgen.New(tx).EntryPolicyHolders(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("entry policy holders: %w", err)
	}
	result := make([]routing.EntryPolicyHolder, len(rows))
	for i, r := range rows {
		result[i] = routing.EntryPolicyHolder{ID: r.ID, Name: r.Name}
	}
	return result, nil
}
func (RoutingReferences) OutboundDirections(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]routing.OutboundDirection, error) {
	rows, err := sqlcgen.New(tx).NamedOutboundDirections(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("outbound directions: %w", err)
	}
	result := make([]routing.OutboundDirection, len(rows))
	for i, r := range rows {
		result[i] = routing.OutboundDirection{CascadeID: r.CascadeID, CascadeName: r.CascadeName, DirectionTag: r.Tag}
	}
	slices.SortStableFunc(result, func(a, b routing.OutboundDirection) int {
		if d := names.Compare(a.CascadeName, b.CascadeName); d != 0 {
			return d
		}
		return cmp.Compare(a.DirectionTag, b.DirectionTag)
	})
	return result, nil
}
func (RoutingReferences) OutboundRedrawNodes(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]uuid.UUID, error) {
	nodes, err := sqlcgen.New(tx).NamedOutboundRedrawNodes(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("outbound redraw nodes: %w", err)
	}
	return nodes, nil
}

type store struct{ queries *sqlcgen.Queries }

// NewReader reads Topology's tables.
func NewReader(db sqlcgen.DBTX) *Reader {
	return &Reader{store: &store{queries: sqlcgen.New(db)}}
}

// SquadExit describes an entry protocol and the directions available for a squad grant.
type SquadExit struct {
	Name          string
	EntryProtocol string
	Directions    map[uuid.UUID][]uuid.UUID
}

// SquadExits reads the cascade and direction pool together before an ACL write.
func (r *Reader) SquadExits(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*SquadExit, error) {
	rows, err := r.store.queries.SquadExitTopology(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("squad exit topology: %w", err)
	}
	out := make(map[uuid.UUID]*SquadExit, len(ids))
	for _, row := range rows {
		exit := out[row.CascadeID]
		if exit == nil {
			exit = &SquadExit{Name: row.Name, Directions: make(map[uuid.UUID][]uuid.UUID)}
			out[row.CascadeID] = exit
		}
		if row.EntryProtocol != nil {
			exit.EntryProtocol = *row.EntryProtocol
		}
		if row.DirectionID != nil {
			nodes := exit.Directions[*row.DirectionID]
			if row.NodeID != nil {
				nodes = append(nodes, *row.NodeID)
			}
			exit.Directions[*row.DirectionID] = nodes
		}
	}
	return out, nil
}

func (s *store) outboundUses(ctx context.Context) (map[uuid.UUID][]OutboundUse, error) {
	rows, err := s.queries.OutboundUses(ctx)
	if err != nil {
		return nil, fmt.Errorf("outbound uses: %w", err)
	}
	out := make(map[uuid.UUID][]OutboundUse)
	for _, r := range rows {
		out[r.OutboundID] = append(out[r.OutboundID], OutboundUse{CascadeID: r.CascadeID, CascadeName: r.CascadeName, DirectionTag: r.Tag})
	}
	return out, nil
}

func (s *store) directionPools(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := s.queries.DirectionPools(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("direction pools: %w", err)
	}
	out := make(map[uuid.UUID][]uuid.UUID, len(ids))
	for _, r := range rows {
		out[r.DirectionID] = append(out[r.DirectionID], r.NodeID)
	}
	return out, nil
}

func (s *store) enabledMembers(ctx context.Context) ([]Member, error) {
	rows, err := s.queries.EnabledCascadeMembers(ctx)
	if err != nil {
		return nil, fmt.Errorf("enabled cascade members: %w", err)
	}
	out := make([]Member, 0, len(rows))
	for _, r := range rows {
		out = append(out, Member{CascadeID: r.ID, CascadeName: r.Name, HideHopsFromSub: r.HideHopsFromSub, NodeID: r.NodeID, Position: r.Position, Kind: r.Kind})
	}
	return out, nil
}

func (s *store) nodePolicyLists(ctx context.Context) ([]NodePolicyLists, error) {
	policies, err := s.queries.NodePolicyNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("node policies: %w", err)
	}
	rules, err := s.queries.NodePolicyRuleLists(ctx)
	if err != nil {
		return nil, fmt.Errorf("node policy rules: %w", err)
	}
	nodes, err := s.queries.NodesOnPolicies(ctx)
	if err != nil {
		return nil, fmt.Errorf("nodes on policies: %w", err)
	}
	at := make(map[uuid.UUID]int, len(policies))
	out := make([]NodePolicyLists, 0, len(policies))
	for i, p := range policies {
		at[p.ID] = i
		out = append(out, NodePolicyLists{ID: p.ID, Name: p.Name})
	}
	for _, r := range rules {
		if i, ok := at[r.PolicyID]; ok {
			out[i].Rules = append(out[i].Rules, PolicyRuleLists{Domain: r.MatchDomain, IP: r.MatchIp})
		}
	}
	for _, n := range nodes {
		if i, ok := at[n.PolicyID]; ok {
			out[i].Nodes = append(out[i].Nodes, n.ID)
		}
	}
	return out, nil
}

func (s *store) policiesOf(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]*uuid.UUID, error) {
	rows, err := s.queries.PoliciesOfNodes(ctx, nodes)
	if err != nil {
		return nil, fmt.Errorf("policies of nodes: %w", err)
	}
	out := make(map[uuid.UUID]*uuid.UUID, len(rows))
	for _, r := range rows {
		out[r.ID] = r.PolicyID
	}
	return out, nil
}

func (s *store) cascadeParts(ctx context.Context, nodes []uuid.UUID) ([]CascadeRef, map[uuid.UUID][]CascadePart, error) {
	rows, err := s.queries.CascadesOfNodes(ctx, nodes)
	if err != nil {
		return nil, nil, fmt.Errorf("cascades of nodes: %w", err)
	}
	cascades := make([]CascadeRef, 0, len(rows))
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		cascades = append(cascades, CascadeRef{ID: r.ID, Name: r.Name, Enabled: r.Enabled})
		ids = append(ids, r.ID)
	}
	parts, err := s.queries.CascadeParts(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("cascade parts: %w", err)
	}
	out := map[uuid.UUID][]CascadePart{}
	for _, p := range parts {
		out[p.CascadeID] = append(out[p.CascadeID], CascadePart{Kind: p.Kind, NodeID: p.NodeID, Position: p.Position, EntryProtocol: p.EntryProtocol})
	}
	return cascades, out, nil
}

func (s *store) cascadeSaved(ctx context.Context, id uuid.UUID) (time.Time, bool, error) {
	rows, err := s.queries.CascadeSaved(ctx, id)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("cascade: %w", err)
	}
	if len(rows) == 0 {
		return time.Time{}, false, nil
	}
	return rows[0], true, nil
}

func (s *store) cascadeMembers(ctx context.Context, id uuid.UUID) ([]memberRow, int, error) {
	rows, err := s.queries.CascadeMemberRows(ctx, id)
	if err != nil {
		return nil, 0, fmt.Errorf("cascade members: %w", err)
	}
	positions, err := s.queries.CascadePositionCount(ctx, id)
	if err != nil {
		return nil, 0, fmt.Errorf("cascade positions: %w", err)
	}
	out := make([]memberRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, memberRow{kind: r.Kind, ord: r.Ord, node: r.NodeID})
	}
	return out, int(positions), nil
}

func (s *store) chainTopology(ctx context.Context, node uuid.UUID, dead []uuid.UUID) (*ChainTopology, error) {
	owner, err := s.queries.ChainOwner(ctx, sqlcgen.ChainOwnerParams{Dead: dead, NodeID: node})
	if err != nil {
		return nil, fmt.Errorf("chain owner: %w", err)
	}
	if len(owner) == 0 {
		return nil, nil
	}
	id := owner[0]
	c, err := s.queries.ChainCascade(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain cascade: %w", err)
	}
	out := &ChainTopology{CascadeID: id, AutoProfile: c.AutoProfile, EntryPolicyID: c.EntryPolicyID}
	positions, err := s.queries.ChainPositions(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain positions: %w", err)
	}
	for _, p := range positions {
		out.Positions = append(out.Positions, ChainPosition{Position: p.Position, EntryProtocol: p.EntryProtocol, LinkParams: p.LinkParams, NodeIDs: p.NodeIds})
	}
	directions, err := s.queries.ChainDirections(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain directions: %w", err)
	}
	for _, d := range directions {
		out.Directions = append(out.Directions, ChainDirection{ID: d.ID, Tag: d.Tag, LinkParams: d.LinkParams, OutboundID: d.OutboundID, NodeIDs: d.NodeIds})
	}
	links, err := s.queries.ChainLinks(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain links: %w", err)
	}
	for _, l := range links {
		out.Links = append(out.Links, ChainLink{FromNodeID: l.FromNodeID, ToNodeID: l.ToNodeID, DirectionTag: l.DirectionTag, Config: l.Config})
	}
	tunnels, err := s.queries.ChainTunnels(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("chain tunnels: %w", err)
	}
	for _, t := range tunnels {
		out.Tunnels = append(out.Tunnels, ChainTunnel{FromNodeID: t.FromNodeID, ToNodeID: t.ToNodeID, Index: t.Index, Port: t.Port, Config: t.Config})
	}
	return out, nil
}

func (s *store) enabledRules(ctx context.Context, policy uuid.UUID) ([]PolicyRule, error) {
	rows, err := s.queries.EnabledPolicyRules(ctx, policy)
	if err != nil {
		return nil, fmt.Errorf("policy rules: %w", err)
	}
	out := make([]PolicyRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, PolicyRule{
			ID: r.ID, MatchDomain: r.MatchDomain, MatchIP: r.MatchIp, MatchPort: r.MatchPort,
			MatchProtocol: r.MatchProtocol, MatchNetwork: r.MatchNetwork, ActionKind: r.ActionKind,
			DirectionTag: r.DirectionTag, DirectionCascadeID: r.DirectionCascadeID,
		})
	}
	return out, nil
}

// ReceivingPortCascades returns the cascades that claim this socket on its receiving node.
func (r *Reader) ReceivingPortCascades(ctx context.Context, id uuid.UUID, port int32, transport string) ([]string, error) {
	rows, err := r.store.queries.ReceivingPortCascades(ctx, sqlcgen.ReceivingPortCascadesParams{NodeID: id, Port: port, Transport: transport})
	if err != nil {
		return nil, fmt.Errorf("read cascade port owners: %w", err)
	}
	return rows, nil
}

// ExposurePortCascades returns enabled cascades that actually own this listener
// on its receiving node, including legacy hop-only links and tunnels.
func (r *Reader) ExposurePortCascades(ctx context.Context, id uuid.UUID, port int32, transport string) ([]string, error) {
	rows, err := r.store.queries.ExposurePortCascades(ctx, sqlcgen.ExposurePortCascadesParams{NodeID: id, Port: port, Transport: transport})
	if err != nil {
		return nil, fmt.Errorf("read enabled cascade exposure ports: %w", err)
	}
	return rows, nil
}

// CascadesUsingNode includes disabled cascades and historical hop layouts.
func (r *Reader) CascadesUsingNode(ctx context.Context, node uuid.UUID) ([]string, error) {
	names, err := r.store.queries.CascadesUsingNode(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("read node cascade references: %w", err)
	}
	return names, nil
}

func (r *Reader) HasNodePolicy(ctx context.Context, id uuid.UUID) (bool, error) {
	ok, err := r.store.queries.HasNodePolicy(ctx, id)
	if err != nil {
		return false, fmt.Errorf("look up node policy: %w", err)
	}
	return ok, nil
}

func AssignNodePolicy(ctx context.Context, tx pgx.Tx, id uuid.UUID, policy *uuid.UUID) error {
	if err := sqlcgen.New(tx).AssignNodePolicy(ctx, sqlcgen.AssignNodePolicyParams{ID: id, PolicyID: policy}); err != nil {
		return fmt.Errorf("assign node policy: %w", err)
	}
	return nil
}
