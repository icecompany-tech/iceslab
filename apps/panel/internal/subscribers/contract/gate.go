package contract

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// GateSources are what the gate reads beside the squads.
type GateSources struct {
	Topology interface {
		GateShapeOf(ctx context.Context, cascade uuid.UUID) (*topology.GateShape, error)
		ChainOnlyEntries(ctx context.Context) ([]topology.ChainOnlyEntry, error)
	}
	Bindings interface {
		ServedOn(ctx context.Context, nodes []uuid.UUID) ([]catalog.ServedBinding, error)
	}
	Policies interface {
		List(ctx context.Context) ([]routing.RoutePolicy, error)
	}
	Nodes interface {
		Live(ctx context.Context, id uuid.UUID) (fleet.NodeRow, bool, error)
	}
}

// Gates answers who may take which tag at an xray entry (A-134).
type Gates struct {
	store *store
	src   GateSources
	asOf  *time.Time
}

// GateKind is cascadeEntryGate's answer: none (the node is no entry of the
// cascade), ungated (its users arrive through the chain and cannot be told apart),
// or a gate.
type GateKind string

// The three answers.
const (
	GateNone     GateKind = "none"
	GateUngated  GateKind = "ungated"
	GateByPeople GateKind = "gate"
)

// Gate is the entry gate of one cascade at one node: each active user who reaches
// the entry, by id, with the tags their subscription hands out there.
type Gate struct {
	Kind          GateKind
	AllowedTagsOf map[string]map[int]bool
}

// chainOnly is entryReachesCascadeOnlyThroughChain (cascade.validation.ts:66).
func chainOnly(protocol *string) bool {
	return protocol != nil && (*protocol == "hysteria" || *protocol == "amneziawg")
}

// EntryGate is cascadeEntryGate and entryGateFor (cascade.service.ts:3440-3495):
// the tags each user may take at this entry, by the subscription's own rule
// (getRouteProfilesByEntryNode), asked once per set of squads.
func (g *Gates) EntryGate(ctx context.Context, node, cascade uuid.UUID) (Gate, error) {
	shape, err := g.src.Topology.GateShapeOf(ctx, cascade)
	if err != nil {
		return Gate{}, fmt.Errorf("gate shape: %w", err)
	}
	if shape == nil || !slices.Contains(shape.EntryNodeIDs, node) {
		return Gate{Kind: GateNone}, nil
	}
	if chainOnly(shape.EntryProtocol) {
		return Gate{Kind: GateUngated}, nil
	}
	memberships, err := g.entryMemberships(ctx)
	if err != nil {
		return Gate{}, err
	}
	groupsOf := map[uuid.UUID][]uuid.UUID{}
	var users []uuid.UUID
	var all []uuid.UUID
	for _, m := range memberships {
		if _, seen := groupsOf[m.UserID]; !seen {
			users = append(users, m.UserID)
		}
		groupsOf[m.UserID] = append(groupsOf[m.UserID], m.GroupID)
		if !slices.Contains(all, m.GroupID) {
			all = append(all, m.GroupID)
		}
	}
	reaches, err := g.reachedAt(ctx, all, node)
	if err != nil {
		return Gate{}, err
	}
	bySet := map[string][]uuid.UUID{}
	var keys []string
	for _, u := range users {
		groups := groupsOf[u]
		if !slices.ContainsFunc(groups, func(x uuid.UUID) bool { return len(reaches[x]) != 0 }) {
			continue
		}
		sorted := make([]string, len(groups))
		for i, x := range groups {
			sorted[i] = x.String()
		}
		slices.Sort(sorted)
		key := strings.Join(sorted, ",")
		if _, seen := bySet[key]; !seen {
			keys = append(keys, key)
		}
		bySet[key] = append(bySet[key], u)
	}
	out := Gate{Kind: GateByPeople, AllowedTagsOf: map[string]map[int]bool{}}
	for _, key := range keys {
		var groups []uuid.UUID
		for _, s := range strings.Split(key, ",") {
			groups = append(groups, uuid.MustParse(s))
		}
		tags, err := g.tagsAt(ctx, shape, groups, reaches)
		if err != nil {
			return Gate{}, err
		}
		for _, u := range bySet[key] {
			out.AllowedTagsOf[u.String()] = tags
		}
	}
	return out, nil
}

// At returns a gate reader with the same eligibility cutoff as membership
// delivery. The regular push uses the Fastify-compatible gate without it.
func (g *Gates) At(asOf time.Time) *Gates {
	scoped := *g
	scoped.asOf = &asOf
	return &scoped
}

func (g *Gates) entryMemberships(ctx context.Context) ([]sqlcgen.ActiveMembershipsRow, error) {
	if g.asOf == nil {
		rows, err := g.store.queries.ActiveMemberships(ctx)
		if err != nil {
			return nil, fmt.Errorf("active entry memberships: %w", err)
		}
		return rows, nil
	}
	rows, err := g.store.queries.NodeRosterMemberships(ctx, *g.asOf)
	if err != nil {
		return nil, fmt.Errorf("eligible entry memberships: %w", err)
	}
	memberships := make([]sqlcgen.ActiveMembershipsRow, 0, len(rows))
	for _, row := range rows {
		if row.GroupID != nil {
			memberships = append(memberships, sqlcgen.ActiveMembershipsRow{UserID: row.UserID, GroupID: *row.GroupID})
		}
	}
	return memberships, nil
}

// reachedAt returns the exact binding IDs each squad reaches on one node
// (bindingsReachedBySquads in user-reach.ts). Both the cascade gate and the
// desired user roster must use the same host narrowing and chain-only switch.
func (g *Gates) reachedAt(ctx context.Context, groups []uuid.UUID, node uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	if len(groups) == 0 {
		return out, nil
	}
	row, found, err := g.src.Nodes.Live(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if !found || row.Status == "disabled" {
		return out, nil
	}
	bindings, err := g.src.Bindings.ServedOn(ctx, []uuid.UUID{node})
	if err != nil {
		return nil, fmt.Errorf("resolve entry bindings: %w", err)
	}
	reached, err := g.reachedBindings(ctx, groups, bindings)
	if err != nil {
		return nil, err
	}
	for grp, bs := range reached {
		for _, b := range bs {
			out[grp] = append(out[grp], b.ID)
		}
	}
	return out, nil
}

// reachedBindings applies profile, host and chain grants within the same squad.
// Callers restrict bindings to live nodes. It serves both membership sync and the cascade gate.
func (g *Gates) reachedBindings(ctx context.Context, groups []uuid.UUID, bindings []catalog.ServedBinding) (map[uuid.UUID][]catalog.ServedBinding, error) {
	out := map[uuid.UUID][]catalog.ServedBinding{}
	grants, err := g.store.queries.ProfilesOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("profiles of squads: %w", err)
	}
	profilesOf := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, x := range grants {
		if profilesOf[x.GroupID] == nil {
			profilesOf[x.GroupID] = map[uuid.UUID]bool{}
		}
		profilesOf[x.GroupID][x.ProfileID] = true
	}
	hostRows, err := g.store.queries.HostRowsOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("host rows of squads: %w", err)
	}
	narrowed := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, x := range hostRows {
		if narrowed[x.GroupID] == nil {
			narrowed[x.GroupID] = map[uuid.UUID]bool{}
		}
		narrowed[x.GroupID][x.HostID] = true
	}
	off, err := g.switchedOff(ctx, groups)
	if err != nil {
		return nil, err
	}
	for _, grp := range groups {
		profiles := profilesOf[grp]
		if profiles == nil {
			continue
		}
		for _, b := range bindings {
			if !profiles[b.ProfileID] || len(b.HostIDs) == 0 || off[grp][b.NodeID.String()+"|"+b.Protocol] {
				continue
			}
			if rows, ok := narrowed[grp]; ok && !slices.ContainsFunc(b.HostIDs, func(h uuid.UUID) bool { return rows[h] }) {
				continue
			}
			out[grp] = append(out[grp], b)
		}
	}
	return out, nil
}

// switchedOff is entriesSwitchedOff (user-reach.ts:42-72): per squad, the entries
// of a chain-only cascade it switched off, keyed node|protocol.
func (g *Gates) switchedOff(ctx context.Context, groups []uuid.UUID) (map[uuid.UUID]map[string]bool, error) {
	rows, err := g.store.queries.CascadesOffOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("cascades off: %w", err)
	}
	out := map[uuid.UUID]map[string]bool{}
	if len(rows) == 0 {
		return out, nil
	}
	entries, err := g.src.Topology.ChainOnlyEntries(ctx)
	if err != nil {
		return nil, fmt.Errorf("chain-only entries: %w", err)
	}
	for _, r := range rows {
		for _, e := range entries {
			if e.CascadeID != r.CascadeID {
				continue
			}
			if out[r.GroupID] == nil {
				out[r.GroupID] = map[string]bool{}
			}
			for _, n := range e.NodeIDs {
				out[r.GroupID][n.String()+"|"+e.Protocol] = true
			}
		}
	}
	return out, nil
}

// tagsAt is getRouteProfilesByEntryNode (cascade.service.ts:1124-1343) for one
// cascade with directions at one entry, for one set of squads, as tags: the
// direction lines, each with the policies granted for it, and Auto first when the
// operator turned it on and the user may take every exit.
//
//nolint:gocognit,gocyclo,cyclop,funlen // one rule of the old code, kept whole to be compared line by line
func (g *Gates) tagsAt(ctx context.Context, shape *topology.GateShape, groups []uuid.UUID, reaches map[uuid.UUID][]uuid.UUID) (map[int]bool, error) {
	tags := map[int]bool{}
	if !shape.Live || len(shape.Directions) == 0 {
		return tags, nil
	}
	speaksHere := func(grp uuid.UUID) bool { return len(reaches[grp]) != 0 }
	offRows, err := g.store.queries.CascadesOffOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("cascades off: %w", err)
	}
	off := map[uuid.UUID]bool{}
	for _, r := range offRows {
		if r.CascadeID == shape.ID {
			off[r.GroupID] = true
		}
	}
	// cascadeIsOffAt: every squad that hands the entry out switched it off.
	if len(off) > 0 {
		speaking := 0
		allOff := true
		for _, grp := range groups {
			if speaksHere(grp) {
				speaking++
				allOff = allOff && off[grp]
			}
		}
		if speaking > 0 && allOff {
			return tags, nil
		}
	}
	exitRows, err := g.store.queries.ExitRowsOfSquads(ctx, sqlcgen.ExitRowsOfSquadsParams{GroupIds: groups, CascadeID: shape.ID})
	if err != nil {
		return nil, fmt.Errorf("exit rows: %w", err)
	}
	allowBy := map[uuid.UUID]map[uuid.UUID]bool{}
	for _, r := range exitRows {
		if off[r.GroupID] {
			continue
		}
		if allowBy[r.GroupID] == nil {
			allowBy[r.GroupID] = map[uuid.UUID]bool{}
		}
		switch {
		case r.DirectionID != nil:
			allowBy[r.GroupID][*r.DirectionID] = true
		case r.ExitNodeID != nil:
			allowBy[r.GroupID][*r.ExitNodeID] = true
		}
	}
	// exitAllowAt: nil is every exit.
	var allowed map[uuid.UUID]bool
	{
		speaks, every := false, false
		union := map[uuid.UUID]bool{}
		for _, grp := range groups {
			if !speaksHere(grp) || off[grp] {
				continue
			}
			speaks = true
			allows, ok := allowBy[grp]
			if !ok {
				every = true
				break
			}
			for k := range allows {
				union[k] = true
			}
		}
		if speaks && !every {
			allowed = union
		}
	}
	grants, err := g.store.queries.PoliciesOfSquads(ctx, groups)
	if err != nil {
		return nil, fmt.Errorf("route policy grants: %w", err)
	}
	policies, err := g.src.Policies.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("route policies: %w", err)
	}
	ordinalOf := map[uuid.UUID]int{}
	for _, p := range policies {
		ordinalOf[p.ID] = int(p.Ordinal)
	}
	ordinalsBy := map[uuid.UUID][]int{}
	for _, x := range grants {
		o, ok := ordinalOf[x.PolicyID]
		if ok && !slices.Contains(ordinalsBy[x.GroupID], o) {
			ordinalsBy[x.GroupID] = append(ordinalsBy[x.GroupID], o)
		}
	}
	// policiesForEntry, as ordinals.
	policiesFor := func(directions []uuid.UUID) []int {
		var out []int
		for _, grp := range groups {
			if !speaksHere(grp) || off[grp] {
				continue
			}
			if allows, ok := allowBy[grp]; ok && !slices.ContainsFunc(directions, func(d uuid.UUID) bool { return allows[d] }) {
				continue
			}
			for _, o := range ordinalsBy[grp] {
				if !slices.Contains(out, o) {
					out = append(out, o)
				}
			}
		}
		return out
	}
	var usable []uuid.UUID
	for _, d := range shape.Directions {
		if d.Serves {
			usable = append(usable, d.ID)
		}
	}
	if shape.AutoProfile && allowed == nil && len(usable) > 1 {
		tags[topology.AutoRouteTag(0)] = true
		for _, o := range policiesFor(usable) {
			tags[topology.AutoRouteTag(o)] = true
		}
	}
	for _, d := range shape.Directions {
		if !d.Serves || (allowed != nil && !allowed[d.ID]) {
			continue
		}
		tags[topology.RouteTag(0, int(d.Tag)-1)] = true
		for _, o := range policiesFor([]uuid.UUID{d.ID}) {
			tags[topology.RouteTag(o, int(d.Tag)-1)] = true
		}
	}
	return tags, nil
}
