package render

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wirecontract "github.com/icecompany-tech/iceslab/packages/contract"
)

// chainOnlyEntry is entryReachesCascadeOnlyThroughChain: users of such an entry
// reach the cascade through the chain alone, and its xray draws none of it.
func chainOnlyEntry(protocol string) bool { return protocol == "hysteria" || protocol == "amneziawg" }

// gateOf is the entry gate of the node's cascade (entryGateFor), asked once per
// render; nil when the node is no xray entry of it.
func (r *Renderer) gateOf(ctx context.Context, node uuid.UUID, t *topo) (map[string]map[int]bool, error) {
	if t.gate != nil || t.gateAsked {
		return t.gate, nil
	}
	t.gateAsked = true
	if len(t.positions) == 0 || t.positions[0].Position != 0 || !slices.Contains(t.positions[0].NodeIDs, node) || chainOnlyEntry(t.entryProtocol) {
		return nil, nil
	}
	g, err := r.chain.Gates.EntryGate(ctx, node, t.cascadeID)
	if err != nil {
		return nil, fmt.Errorf("entry gate: %w", err)
	}
	if g.Kind == subscribers.GateByPeople {
		t.gate = g.AllowedTagsOf
	}
	return t.gate, nil
}

// xrayTopology is the cascade as the xray builder takes it, from this node's side.
func (r *Renderer) xrayTopology(ctx context.Context, node uuid.UUID, t *topo, password *string) (cascadeconfig.Topology, error) {
	gate, err := r.gateOf(ctx, node, t)
	if err != nil {
		return cascadeconfig.Topology{}, err
	}
	out := cascadeconfig.Topology{Hosts: map[string]string{}, Auto: t.auto, ChainSocksPassword: password, EntryUserGate: gate}
	for _, p := range t.positions {
		out.Positions = append(out.Positions, cascadeconfig.Position{Position: int(p.Position), NodeIDs: ids(p.NodeIDs)})
	}
	for _, d := range t.directions {
		out.Directions = append(out.Directions, cascadeconfig.Direction{Tag: d.tag, NodeIDs: ids(d.nodeIDs), Outbound: d.outbound != nil})
	}
	for _, l := range t.links {
		out.Links = append(out.Links, cascadeconfig.Link{FromNodeID: l.from.String(), ToNodeID: l.to.String(), DirectionTag: l.tag, Cred: l.cred})
	}
	for id, h := range t.hosts {
		out.Hosts[id.String()] = h
	}
	for _, p := range t.policies {
		out.Policies = append(out.Policies, cascadeconfig.Policy{Ordinal: p.Ordinal, DirectDomains: p.DirectDomains, BlockDomains: p.BlockDomains})
	}
	if password != nil && slices.ContainsFunc(out.Policies, func(p cascadeconfig.Policy) bool { return len(p.BlockDomains) > 0 }) {
		rules, err := r.chain.Topology.EnabledRulesOf(ctx, node)
		if err != nil {
			return cascadeconfig.Topology{}, fmt.Errorf("handover node policy: %w", err)
		}
		for _, rule := range rules {
			if rule.ActionKind == wirecontract.PolicyActionDirect || rule.ActionKind == wirecontract.PolicyActionWarp {
				out.HandoverBypass = true
				break
			}
		}
	}
	return out, nil
}

func ids(xs []uuid.UUID) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = x.String()
	}
	return out
}

// wire is toWireFragments (cascade.service.ts:2603-2619): the node ships its own
// direct outbound, so the builder's goes.
func wire(h *cascadeconfig.HopConfig) (json.RawMessage, error) {
	out := map[string]any{"inbounds": h.Inbounds, "routingRules": h.RoutingRules}
	outbounds := []cascadeconfig.Obj{}
	for _, o := range h.Outbounds {
		if o["tag"] != "direct" {
			outbounds = append(outbounds, o)
		}
	}
	out["outbounds"] = outbounds
	if h.LinkIngressPort != nil {
		out["linkIngressPort"] = *h.LinkIngressPort
	}
	if h.LinkAllowFrom != nil {
		out["linkAllowFrom"] = h.LinkAllowFrom
	}
	if h.Balancers != nil {
		out["balancers"] = h.Balancers
	}
	if h.Observatory != nil {
		out["observatory"] = h.Observatory
	}
	return marshal(out)
}

// xrayCells are the link cells xray carries (LINK_CELL_ENGINES): a leg in another
// cell exists only inside the chain process.
func xrayCell(protocol string) bool { return protocol == "vless" || protocol == "shadowsocks" }

// legacyFragments is buildCascadeFragmentsForNode (cascade.service.ts:3139-3251):
// the drawing an agent without a chain applies, from the topology first and from
// the hops of a cascade written before it; nil when the node's xray draws none.
func (r *Renderer) legacyFragments(ctx context.Context, node uuid.UUID) (json.RawMessage, error) {
	t, err := r.readTopology(ctx, node)
	if err != nil {
		return nil, err
	}
	if t != nil {
		for _, link := range t.links {
			if link.underlay == "gre" {
				if r.chain.GRE == nil {
					return nil, fmt.Errorf("node %s: GRE cascade cannot use the legacy renderer", node)
				}
				// An active GRE topology is rendered by chainFor below. Returning
				// no legacy fragments keeps Request from rejecting it before the
				// confirmed material and proof have been assembled.
				return nil, nil
			}
		}
		if len(t.positions) > 0 && slices.Contains(t.positions[0].NodeIDs, node) && chainOnlyEntry(t.entryProtocol) {
			return nil, nil
		}
		moot, err := r.legacyMoot(ctx, node, t)
		if err != nil || moot {
			return nil, err
		}
		in, err := r.xrayTopology(ctx, node, t, nil)
		if err != nil {
			return nil, err
		}
		hop, err := cascadeconfig.TopologyFragments(node.String(), in)
		if err != nil {
			return nil, fmt.Errorf("cascade fragments: %w", err)
		}
		if hop != nil {
			return wire(hop)
		}
	}
	return r.hopFragments(ctx, node)
}

// legacyMoot is legacyDrawingIsMoot (cascade.service.ts:3107-3119): the node dials
// a named outbound, has a leg in a cell xray cannot carry, or runs its chain.
func (r *Renderer) legacyMoot(ctx context.Context, node uuid.UUID, t *topo) (bool, error) {
	if len(t.foreignOf(node)) > 0 {
		return true, nil
	}
	for _, l := range t.links {
		if (l.from == node || l.to == node) && !xrayCell(l.cred.Protocol) {
			return true, nil
		}
	}
	row, found, err := r.chain.Nodes.Live(ctx, node)
	if err != nil {
		return false, fmt.Errorf("node: %w", err)
	}
	var status struct {
		Running *bool `json:"running"`
	}
	if found && json.Unmarshal(row.ChainStatus, &status) == nil && status.Running != nil && *status.Running {
		return true, nil
	}
	return false, nil
}

// policiesByOrdinal is Бк-175: the route policies drawn at an entry in the order of
// their ordinals, whatever order the rows come in. The old hop path read them with
// no order, so two reads of one cascade could draw it two ways.
func policiesByOrdinal(list []routing.RoutePolicy) []cascadeconfig.Policy {
	sorted := slices.Clone(list)
	sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].Ordinal < sorted[b].Ordinal })
	out := make([]cascadeconfig.Policy, 0, len(sorted))
	for _, p := range sorted {
		spell := func(xs []string) []string {
			s := make([]string, len(xs))
			for i, x := range xs {
				s[i] = routing.XrayGeoEntry(x)
			}
			return s
		}
		out = append(out, cascadeconfig.Policy{Ordinal: int(p.Ordinal), DirectDomains: spell(p.DirectDomains), BlockDomains: spell(p.BlockDomains)})
	}
	return out
}

// hopFragments is the hop path of buildCascadeFragmentsForNode
// (cascade.service.ts:3156-3251).
func (r *Renderer) hopFragments(ctx context.Context, node uuid.UUID) (json.RawMessage, error) {
	c, err := r.chain.Topology.HopCascadeOf(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("hop cascade: %w", err)
	}
	if c == nil || len(c.Hops) < 2 {
		return nil, nil
	}
	for _, h := range c.Hops {
		if h.Position == 0 && h.NodeID == node && h.EntryProtocol != nil && chainOnlyEntry(*h.EntryProtocol) {
			return nil, nil
		}
	}
	nodeIDs := make([]uuid.UUID, 0, len(c.Hops))
	for _, h := range c.Hops {
		nodeIDs = append(nodeIDs, h.NodeID)
	}
	addresses, err := r.chain.Nodes.Addresses(ctx, nodeIDs)
	if err != nil {
		return nil, fmt.Errorf("hop addresses: %w", err)
	}
	hops := make([]cascadeconfig.HopInput, 0, len(c.Hops))
	for _, h := range c.Hops {
		hops = append(hops, cascadeconfig.HopInput{NodeID: h.NodeID.String(), Position: int(h.Position), NodeHost: linkHost(addresses[h.NodeID])})
	}
	list, err := r.chain.Policies.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("route policies: %w", err)
	}
	policies := policiesByOrdinal(list)
	var configs []cascadeconfig.HopConfig
	if c.Mode == "balancer" {
		var creds []chainconfig.LinkCred
		for _, h := range c.Hops[1:] {
			cred := chainconfig.ParseLinkCred(h.LinkConfig)
			if cred == nil {
				return nil, nil
			}
			creds = append(creds, *cred)
		}
		configs, err = cascadeconfig.BalancerConfigs(hops[0], hops[1:], creds, policies)
	} else {
		var creds []chainconfig.LinkCred
		for _, h := range c.Hops[:len(c.Hops)-1] {
			cred := chainconfig.ParseLinkCred(h.LinkConfig)
			if cred == nil {
				return nil, nil
			}
			creds = append(creds, *cred)
		}
		configs, err = cascadeconfig.ChainConfigs(hops, creds, policies)
	}
	if err != nil {
		return nil, fmt.Errorf("cascade fragments: %w", err)
	}
	for i := range configs {
		if configs[i].NodeID == node.String() {
			return wire(&configs[i])
		}
	}
	return nil, nil
}

// xrayUserCore is the hand-over an xray entry's user core gets under a chain
// (userCoreFor, cascade.service.ts:2898-2899); nil when the builder draws nothing.
func (r *Renderer) xrayUserCore(ctx context.Context, node uuid.UUID, t *topo, secret string) (json.RawMessage, error) {
	in, err := r.xrayTopology(ctx, node, t, &secret)
	if err != nil {
		return nil, err
	}
	hop, err := cascadeconfig.TopologyFragments(node.String(), in)
	if err != nil {
		return nil, fmt.Errorf("cascade hand-over: %w", err)
	}
	if hop == nil {
		return nil, nil
	}
	return wire(hop)
}
