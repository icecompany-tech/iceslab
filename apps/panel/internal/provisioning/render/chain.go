package render

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/packages/contract"
)

type chainTopology interface {
	ChainTopologyOf(ctx context.Context, node uuid.UUID) (*topology.ChainTopology, error)
	EnabledRulesOf(ctx context.Context, node uuid.UUID) ([]topology.PolicyRule, error)
	NodePolicyRules(ctx context.Context, node uuid.UUID) ([]topology.PolicyRule, bool, error)
	HopCascadeOf(ctx context.Context, node uuid.UUID) (*topology.HopCascade, error)
	LegsFrom(ctx context.Context, cascade, node uuid.UUID, tag int32) (int, error)
}

type routePolicies interface {
	List(ctx context.Context) ([]routing.RoutePolicy, error)
}

type outbounds interface {
	ByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]routing.RawOutbound, error)
}

type chainNodes interface {
	LiveAddresses(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	Addresses(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	ChainSecret(ctx context.Context, id uuid.UUID) ([]byte, bool, error)
	Live(ctx context.Context, id uuid.UUID) (fleet.NodeRow, bool, error)
}

// GREMaterialSource supplies only a currently active, validated allocation.
// The provisioning package deliberately has no fallback source: until PANEL
// wires the coordinator snapshot here, a GRE topology fails closed.
type GREMaterialSource interface {
	ActiveGREMaterial(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, int32, time.Time) (contract.ChainGRETunnel, error)
}

type entryGates interface {
	EntryGate(ctx context.Context, node, cascade uuid.UUID) (subscribers.Gate, error)
}

// ChainSources are what a node's chain is read from.
type ChainSources struct {
	Topology  chainTopology
	Policies  routePolicies
	Outbounds outbounds
	Nodes     chainNodes
	Gates     entryGates
	GRE       GREMaterialSource
}

// WithChain gives the renderer what it reads a chain from.
func (r *Renderer) WithChain(s ChainSources) *Renderer {
	r.chain = &s
	return r
}

// topo is the cascade around a node as the renderers take it (TopologyInput).
type topo struct {
	cascadeID     uuid.UUID
	positions     []topology.ChainPosition
	directions    []topoDirection
	links         []topoLink
	hosts         map[uuid.UUID]string
	policies      []chainconfig.RoutePolicy
	auto          bool
	entryOrdinal  *int
	entryProtocol string
	tunnels       []topoTunnel
	// The entry gate, asked on first use (gateOf).
	gate      map[string]map[int]bool
	gateAsked bool
}

type topoDirection struct {
	tag      int
	nodeIDs  []uuid.UUID
	outbound *routing.RawOutbound
}

type topoLink struct {
	from, to uuid.UUID
	tag      int
	cred     chainconfig.LinkCred
	underlay string
	gre      *contract.ChainGRETunnel
}

type topoTunnel struct {
	from, to uuid.UUID
	t        chainconfig.Tunnel
}

func greMultiProtocol(protocol string) bool {
	return protocol == "vless" || protocol == "hy2" || protocol == "tuic"
}

func nodeHasGREMultiProtocol(row fleet.NodeRow) bool {
	var report struct {
		GREMultiProtocolV1 bool `json:"greMultiProtocolV1"`
	}
	return json.Unmarshal(row.Cores, &report) == nil && report.GREMultiProtocolV1
}

func (r *Renderer) requireGREMultiProtocol(ctx context.Context, node uuid.UUID, t *topo) error {
	checked := map[uuid.UUID]bool{}
	for _, link := range t.links {
		if link.underlay != "gre" || !greMultiProtocol(link.cred.Protocol) {
			continue
		}
		for _, endpoint := range []uuid.UUID{link.from, link.to} {
			if checked[endpoint] {
				continue
			}
			checked[endpoint] = true
			row, found, err := r.chain.Nodes.Live(ctx, endpoint)
			if err != nil {
				return fmt.Errorf("node %s: read GRE multi-protocol capability for %s: %w", node, endpoint, err)
			}
			if !found || !nodeHasGREMultiProtocol(row) {
				return fmt.Errorf("node %s: GRE %s link %s→%s requires greMultiProtocolV1 on both endpoints", node, link.cred.Protocol, link.from, link.to)
			}
		}
	}
	return nil
}

// underlayOf is the stored underlay, or "" when not set.
func underlayOf(raw []byte) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	if u, ok := v["underlay"].(string); ok && (u == "awg" || u == "direct" || u == "gre") {
		return u
	}
	return ""
}

// legUnderlay is legUnderlay (cascade-tunnel.ts:207-226).
func legUnderlay(t *topology.ChainTopology, from, to uuid.UUID, tag int) string {
	or := func(a, b string) string {
		if a != "" {
			return a
		}
		return b
	}
	ps := t.Positions
	if len(ps) > 0 {
		last := ps[len(ps)-1]
		for _, d := range t.Directions {
			if int(d.Tag) == tag && slices.Contains(last.NodeIDs, from) && slices.Contains(d.NodeIDs, to) {
				return or(or(underlayOf(d.LinkParams), underlayOf(last.LinkParams)), "direct")
			}
			if int(d.Tag) == tag {
				break
			}
		}
	}
	for step := 0; step+1 < len(ps); step++ {
		if slices.Contains(ps[step].NodeIDs, from) && slices.Contains(ps[step+1].NodeIDs, to) {
			return or(underlayOf(ps[step].LinkParams), "direct")
		}
	}
	return "direct"
}

// A pre-existing GRE topology may come from a newer panel. It is resolved
// below only through an active material source; a missing source fails closed.
func hasGREUnderlay(t *topology.ChainTopology) bool {
	for i := 0; i+1 < len(t.Positions); i++ {
		if underlayOf(t.Positions[i].LinkParams) == "gre" {
			return true
		}
	}
	var last string
	if len(t.Positions) > 0 {
		last = underlayOf(t.Positions[len(t.Positions)-1].LinkParams)
	}
	for _, dir := range t.Directions {
		selected := underlayOf(dir.LinkParams)
		if selected == "gre" || (selected == "" && last == "gre" && len(dir.NodeIDs) != 0) {
			return true
		}
	}
	return false
}

// linkHost is linkHostOf: the address without the agent's port, unbracketed.
func linkHost(address string) string {
	h := hostFromAddress(address)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		return h[1 : len(h)-1]
	}
	return h
}

// readTopology is readTopologyForNode (cascade.service.ts:3261-3423), the parts the
// chain reads; nil when the node's chain is drawn from no cascade, or a stored leg
// does not parse.
func (r *Renderer) readTopology(ctx context.Context, node uuid.UUID) (*topo, error) {
	t, err := r.chain.Topology.ChainTopologyOf(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("chain topology: %w", err)
	}
	if t == nil {
		return nil, nil
	}
	if hasGREUnderlay(t) && r.chain.GRE == nil {
		return nil, fmt.Errorf("node %s: GRE cascade cannot be rendered without active tunnel material", node)
	}
	var outIDs []uuid.UUID
	for _, d := range t.Directions {
		if d.OutboundID != nil {
			outIDs = append(outIDs, *d.OutboundID)
		}
	}
	outs, err := r.chain.Outbounds.ByID(ctx, outIDs)
	if err != nil {
		return nil, fmt.Errorf("outbounds: %w", err)
	}
	out := &topo{cascadeID: t.CascadeID, positions: t.Positions, auto: t.AutoProfile}
	for _, d := range t.Directions {
		dir := topoDirection{tag: int(d.Tag), nodeIDs: d.NodeIDs}
		if d.OutboundID != nil {
			o, ok := outs[*d.OutboundID]
			if ok {
				if o.Type != "vless" && o.Type != "socks" {
					return nil, fmt.Errorf("node %s: direction %d stands on a %s outbound, which no direction may", node, d.Tag, o.Type)
				}
				dir.outbound = &o
			}
		}
		out.directions = append(out.directions, dir)
	}
	for _, x := range t.Tunnels {
		cred := chainconfig.ParseTunnelCred(x.Config)
		if cred == nil {
			continue
		}
		out.tunnels = append(out.tunnels, topoTunnel{from: x.FromNodeID, to: x.ToNodeID, t: chainconfig.Tunnel{
			FromNodeID: x.FromNodeID.String(), ToNodeID: x.ToNodeID.String(), Index: int(x.Index), Port: int(x.Port), Cred: *cred,
		}})
	}
	var ids []uuid.UUID
	for _, l := range t.Links {
		for _, id := range []uuid.UUID{l.FromNodeID, l.ToNodeID} {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	addresses, err := r.chain.Nodes.LiveAddresses(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("addresses: %w", err)
	}
	out.hosts = map[uuid.UUID]string{}
	for id, a := range addresses {
		out.hosts[id] = linkHost(a)
	}
	for _, l := range t.Links {
		cred := chainconfig.ParseLinkCred(l.Config)
		if cred == nil {
			return nil, nil
		}
		link := topoLink{
			from: l.FromNodeID, to: l.ToNodeID, tag: int(l.DirectionTag), cred: *cred,
			underlay: legUnderlay(t, l.FromNodeID, l.ToNodeID, int(l.DirectionTag)),
		}
		if link.underlay == "gre" && (link.from == node || link.to == node) {
			if r.chain.GRE == nil {
				return nil, fmt.Errorf("node %s: GRE link %s→%s has no active material source", node, link.from, link.to)
			}
			material, err := r.chain.GRE.ActiveGREMaterial(ctx, t.CascadeID, link.from, link.to, node, l.DirectionTag, time.Now().UTC())
			if err != nil {
				return nil, fmt.Errorf("node %s: read active GRE material: %w", node, err)
			}
			if err := chainconfig.ValidateGREMaterial(material, link.from, link.to); err != nil {
				return nil, fmt.Errorf("node %s: invalid active GRE material: %w", node, err)
			}
			link.gre = &material
		}
		out.links = append(out.links, link)
	}
	policies, err := r.chain.Policies.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("route policies: %w", err)
	}
	gre := hasGREUnderlay(t)
	for _, p := range policies {
		// Route policies are global catalog records. A GRE chain may carry only
		// its explicitly selected entry policy; an unassigned catalog record is
		// not applicable to this chain and must not make GRE rendering fail or
		// add an unrelated policy slot. Keep the selected policy intact so its
		// ACL and constraints are not silently lost. Legacy/direct chains retain
		// the historical all-policies behavior.
		if gre && (t.EntryPolicyID == nil || p.ID != *t.EntryPolicyID) {
			continue
		}
		out.policies = append(out.policies, chainconfig.RoutePolicy{Ordinal: int(p.Ordinal), DirectDomains: p.DirectDomains, BlockDomains: p.BlockDomains})
		if t.EntryPolicyID != nil && p.ID == *t.EntryPolicyID {
			o := int(p.Ordinal)
			out.entryOrdinal = &o
		}
	}
	for _, p := range t.Positions {
		if p.Position == 0 && p.EntryProtocol != nil {
			out.entryProtocol = *p.EntryProtocol
		}
	}
	return out, nil
}

func (t *topo) foreignOf(node uuid.UUID) []chainconfig.ForeignOut {
	if len(t.positions) == 0 || !slices.Contains(t.positions[len(t.positions)-1].NodeIDs, node) {
		return nil
	}
	var out []chainconfig.ForeignOut
	for _, d := range t.directions {
		if d.outbound == nil {
			continue
		}
		var cfg map[string]any
		_ = json.Unmarshal(d.outbound.Config, &cfg) // config ?? {}: what is not an object is none
		if cfg == nil {
			cfg = map[string]any{}
		}
		out = append(out, chainconfig.ForeignOut{Tag: d.tag, Type: d.outbound.Type, Config: cfg})
	}
	return out
}

func (t *topo) roleOf(node uuid.UUID) string {
	incoming, outgoing := false, len(t.foreignOf(node)) > 0
	for _, l := range t.links {
		incoming = incoming || l.to == node
		outgoing = outgoing || l.from == node
	}
	switch {
	case !incoming && !outgoing:
		return ""
	case len(t.positions) > 0 && slices.Contains(t.positions[0].NodeIDs, node):
		return "entry"
	}
	for _, d := range t.directions {
		if slices.Contains(d.nodeIDs, node) {
			return "exit"
		}
	}
	return "transit"
}

func (t *topo) tunnelUnder(l topoLink) *topoTunnel {
	if l.underlay != "awg" {
		return nil
	}
	for i := range t.tunnels {
		if t.tunnels[i].from == l.from && t.tunnels[i].to == l.to {
			return &t.tunnels[i]
		}
	}
	return nil
}

func (t *topo) greTunnels(node uuid.UUID) []contract.ChainGRETunnel {
	seen := map[string]bool{}
	var out []contract.ChainGRETunnel
	for _, l := range t.links {
		if l.gre == nil || (l.from != node && l.to != node) || seen[l.gre.LinkID] {
			continue
		}
		seen[l.gre.LinkID] = true
		out = append(out, *l.gre)
	}
	return out
}

// inputFor is chainInputFor (cascade.service.ts:2933-3049); nil when no chain.
func (t *topo) inputFor(node uuid.UUID, role, secret string) (*chainconfig.Input, error) {
	var out []chainconfig.LegOut
	greOut := false
	mine := 0
	for _, l := range t.links {
		if l.from != node {
			continue
		}
		mine++
		host, ok := t.hosts[l.to]
		if l.underlay == "gre" {
			if l.gre == nil {
				return nil, fmt.Errorf("GRE link %s→%s has no active material", l.from, l.to)
			}
			var err error
			host, err = chainconfig.GREInnerAddress(*l.gre, false)
			if err != nil {
				return nil, fmt.Errorf("GRE outbound inner address: %w", err)
			}
		} else if !ok {
			continue
		}
		if tun := t.tunnelUnder(l); tun != nil {
			_, _, to, err := chainconfig.TunnelAddresses(tun.t.Index)
			if err != nil {
				return nil, fmt.Errorf("tunnel: %w", err)
			}
			out = append(out, chainconfig.LegOut{Tag: l.tag, Host: to, Cred: l.cred, Via: "awg-l" + fmt.Sprint(tun.t.Index)})
			continue
		}
		leg := chainconfig.LegOut{Tag: l.tag, Host: host, Cred: l.cred}
		if l.underlay == "gre" {
			leg.Via = l.gre.Iface
			var sourceErr error
			leg.Source, sourceErr = chainconfig.GREInnerAddress(*l.gre, true)
			if sourceErr != nil {
				return nil, fmt.Errorf("GRE outbound local address: %w", sourceErr)
			}
			greOut = true
		}
		out = append(out, leg)
	}
	if len(out) != mine {
		return nil, nil
	}
	var incoming []topoLink
	for _, l := range t.links {
		if l.to == node {
			incoming = append(incoming, l)
		}
	}
	var inLeg *chainconfig.LegIn
	if len(incoming) > 0 {
		inLeg = &chainconfig.LegIn{Cred: incoming[0].cred}
		all := true
		greIncoming, publicIncoming := false, false
		var listen []string
		for _, l := range incoming {
			if l.underlay == "gre" {
				if l.gre == nil {
					return nil, fmt.Errorf("GRE link %s→%s has no active material", l.from, l.to)
				}
				local, err := chainconfig.GREInnerAddress(*l.gre, true)
				if err != nil {
					return nil, fmt.Errorf("GRE inbound local address: %w", err)
				}
				greIncoming = true
				if !slices.Contains(listen, local) {
					listen = append(listen, local)
				}
				continue
			}
			tun := t.tunnelUnder(l)
			if tun == nil {
				publicIncoming = true
				all = false
				continue
			}
			_, _, to, err := chainconfig.TunnelAddresses(tun.t.Index)
			if err != nil {
				return nil, fmt.Errorf("tunnel: %w", err)
			}
			if !slices.Contains(listen, to) {
				listen = append(listen, to)
			}
		}
		if greIncoming && publicIncoming {
			return nil, fmt.Errorf("GRE and public incoming legs cannot share one chain listener")
		}
		if all || (greIncoming && !publicIncoming) {
			inLeg.Listen = listen
			inLeg.GRE = greIncoming
		}
		for _, l := range incoming {
			c := chainconfig.LegClient{Tag: l.tag}
			if l.cred.Protocol == "vless" {
				uuid := l.cred.UUID
				c.UUID = &uuid
				if l.cred.Reality != nil {
					short := l.cred.Reality.ShortID
					c.ShortID = &short
				}
			}
			inLeg.Clients = append(inLeg.Clients, c)
		}
	}
	foreign := t.foreignOf(node)
	selfHost := t.hosts[node]
	if role == "entry" {
		var tags []int
		for _, l := range out {
			if !slices.Contains(tags, l.Tag) {
				tags = append(tags, l.Tag)
			}
		}
		for _, f := range foreign {
			if !slices.Contains(tags, f.Tag) {
				tags = append(tags, f.Tag)
			}
		}
		sort.Ints(tags)
		directionTags := tags
		if !greOut && (t.entryProtocol == "hysteria" || t.entryProtocol == "amneziawg" || (t.auto && len(tags) > 1)) {
			directionTags = append([]int{0}, tags...)
		}
		if directionTags == nil {
			directionTags = []int{}
		}
		in := &chainconfig.Input{Role: role, SocksPassword: secret, SelfHost: selfHost, DirectionTags: directionTags, Out: out, Foreign: foreign, GRE: greOut}
		if in.Out == nil {
			in.Out = []chainconfig.LegOut{}
		}
		policies, sets := chainconfig.PoliciesOf(t.policies)
		if len(policies) > 0 {
			in.Policies, in.RuleSets = policies, sets
		}
		if t.entryProtocol == "amneziawg" {
			o := 0
			if t.entryOrdinal != nil {
				o = *t.entryOrdinal
			}
			in.TProxy = &chainconfig.TProxy{Ordinal: o}
		}
		return in, nil
	}
	if inLeg == nil {
		return nil, nil
	}
	if role == "exit" {
		return &chainconfig.Input{Role: role, SocksPassword: secret, In: inLeg, GRE: inLeg.GRE}, nil
	}
	return &chainconfig.Input{Role: role, SocksPassword: secret, SelfHost: selfHost, In: inLeg, Out: out, Foreign: foreign, GRE: greOut || inLeg.GRE}, nil
}

// exitPolicy is exitPolicyFor (cascade.service.ts:2775-2810): the node policy of an
// exit as its chain's rules, refused when it routes into WARP with no usable account.
func (r *Renderer) exitPolicy(ctx context.Context, node uuid.UUID, facts fleet.RenderFacts, in *chainconfig.Input) error {
	stored, err := r.chain.Topology.EnabledRulesOf(ctx, node)
	if err != nil {
		return fmt.Errorf("node policy: %w", err)
	}
	var rules []chainconfig.NodePolicyRule
	for _, rule := range stored {
		domain, _ := chainconfig.SplitPolicyEntries(rule.MatchDomain)
		_, ip := chainconfig.SplitPolicyEntries(rule.MatchIP)
		port := ""
		if rule.MatchPort != nil && *rule.MatchPort != "" && chainconfig.IsPortList(*rule.MatchPort) {
			port = *rule.MatchPort
		}
		var protocol []string
		for _, p := range rule.MatchProtocol {
			if slices.Contains([]string{"http", "tls", "quic", "bittorrent"}, p) {
				protocol = append(protocol, p)
			}
		}
		if (len(rule.MatchDomain) > 0 && len(domain) == 0) || (len(rule.MatchIP) > 0 && len(ip) == 0) ||
			(rule.MatchPort != nil && *rule.MatchPort != "" && port == "") || (len(rule.MatchProtocol) > 0 && len(protocol) == 0) {
			continue
		}
		network := ""
		if rule.MatchNetwork != nil {
			network = *rule.MatchNetwork
		}
		rules = append(rules, chainconfig.NodePolicyRule{Domain: domain, IP: ip, Port: port, Protocol: protocol, Network: network, Action: rule.ActionKind})
	}
	out, sets, usesWarp := chainconfig.NodePolicyOf(rules)
	if len(out) == 0 {
		return nil
	}
	ep := &chainconfig.ExitPolicy{Rules: out}
	if usesWarp {
		acct := map[string]any{}
		if facts.WarpEnabled {
			acct = object(facts.WarpAccount)
		}
		secret, _ := acct["secretKey"].(string)
		addrs, _ := acct["address"].([]any)
		if secret == "" || len(addrs) == 0 {
			return fmt.Errorf("node %s: the node policy routes into WARP and this exit has no usable WARP account (enable WARP on the node)", node)
		}
		w := &chainconfig.Warp{PrivateKey: secret}
		for _, a := range addrs {
			if s, ok := a.(string); ok {
				w.Address = append(w.Address, s)
			}
		}
		w.PublicKey, _ = acct["publicKey"].(string)
		w.Endpoint, _ = acct["endpoint"].(string)
		if res, ok := acct["reserved"].([]any); ok {
			for _, x := range res {
				if n, ok := x.(float64); ok {
					w.Reserved = append(w.Reserved, int(n))
				}
			}
		}
		ep.Warp = w
	}
	in.ExitPolicy = ep
	if len(sets) > 0 {
		in.RuleSets = sets
	}
	return nil
}

// awgPort is awgInterfacePort (cascade.service.ts:2823-2838): the highest port of a
// pushed AmneziaWG binding of the generation, 0 for none.
func awgPort(bindings []catalog.PushedBinding, generation int16) int {
	port := 0
	for _, b := range bindings {
		if b.Protocol != "amneziawg" {
			continue
		}
		g := int16(1)
		if b.AwgProtocol != nil {
			g = *b.AwgProtocol
		}
		if (generation == 3) != (g == 3) || (generation == 1 && g != 1) {
			continue
		}
		if int(b.Port) > port {
			port = int(b.Port)
		}
	}
	return port
}

// chainFor is getChainForNode (cascade.service.ts:2678-2723), read only.
func (r *Renderer) chainFor(ctx context.Context, node uuid.UUID, facts fleet.RenderFacts, bindings []catalog.PushedBinding) (*contract.NodeChain, error) {
	t, err := r.readTopology(ctx, node)
	if err != nil || t == nil {
		return nil, err
	}
	role := t.roleOf(node)
	if role == "" {
		return nil, nil
	}
	if err := r.requireGREMultiProtocol(ctx, node, t); err != nil {
		return nil, err
	}
	raw, found, err := r.chain.Nodes.ChainSecret(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("chain secret: %w", err)
	}
	if !found || raw == nil {
		return nil, &MaterialMissing{Node: node, Material: "chain_secret"}
	}
	secret := base64.RawURLEncoding.EncodeToString(raw)
	in, err := t.inputFor(node, role, secret)
	if err != nil || in == nil {
		return nil, err
	}
	if role == "exit" {
		if err := r.exitPolicy(ctx, node, facts, in); err != nil {
			return nil, err
		}
	}
	config, err := chainconfig.Render(*in)
	if err != nil {
		return nil, fmt.Errorf("chain config: %w", err)
	}
	rawConfig, err := marshal(config)
	if err != nil {
		return nil, err
	}
	out := &contract.NodeChain{Engine: "singbox", Config: rawConfig, SocksPassword: secret, Socks: []contract.ChainSocks{}}
	out.GRETunnels = t.greTunnels(node)
	for _, tag := range in.DirectionTags {
		out.Socks = append(out.Socks, contract.ChainSocks{Tag: tag, Port: 26000 + tag})
	}
	if role == "entry" {
		switch t.entryProtocol {
		case "amneziawg":
			uc := &contract.ChainUserCore{Engine: "amneziawg"}
			if p := awgPort(bindings, 1); p > 0 {
				uc.TProxy = &contract.ChainUserCoreTProxy{Port: 25000, Mark: uint32(0x10000 + p)}
			}
			if p := awgPort(bindings, 3); p > 0 {
				uc.TProxy3 = &contract.ChainUserCoreTProxy{Port: 25000, Mark: uint32(0x10000 + p)}
			}
			if uc.TProxy != nil || uc.TProxy3 != nil {
				out.UserCore = uc
			}
		case "hysteria":
			o := 0
			if t.entryOrdinal != nil {
				o = *t.entryOrdinal
			}
			// Ordinary entries prepend Auto. GRE admits only its single bound direction.
			if len(out.Socks) == 0 || (in.GRE && (len(out.Socks) != 1 || out.Socks[0].Tag <= 0)) ||
				(!in.GRE && out.Socks[0].Tag != 0) {
				return nil, fmt.Errorf("chain: missing or ambiguous Hysteria SOCKS listener")
			}
			out.UserCore = &contract.ChainUserCore{Engine: "hysteria", Socks: &contract.ChainUserCoreSocks{Port: out.Socks[0].Port, Username: fmt.Sprintf("p%d", o), Password: secret}}
		default:
			fragments, err := r.xrayUserCore(ctx, node, t, secret)
			if err != nil {
				return nil, err
			}
			if fragments != nil {
				out.UserCore = &contract.ChainUserCore{Engine: "xray", Fragments: fragments}
			}
		}
	}
	var mineTunnels []topoTunnel
	for _, x := range t.tunnels {
		if x.from == node || x.to == node {
			mineTunnels = append(mineTunnels, x)
		}
	}
	sort.SliceStable(mineTunnels, func(i, j int) bool { return mineTunnels[i].t.Index < mineTunnels[j].t.Index })
	for _, x := range mineTunnels {
		iface := "awg-l" + fmt.Sprint(x.t.Index)
		if x.from == node {
			conf, err := chainconfig.TunnelConf(x.t, "from", t.hosts[x.to])
			if err != nil {
				return nil, fmt.Errorf("tunnel conf: %w", err)
			}
			out.Tunnels = append(out.Tunnels, contract.ChainTunnel{Iface: iface, Conf: conf})
			continue
		}
		conf, err := chainconfig.TunnelConf(x.t, "to", "")
		if err != nil {
			return nil, fmt.Errorf("tunnel conf: %w", err)
		}
		out.Tunnels = append(out.Tunnels, contract.ChainTunnel{Iface: iface, Conf: conf, ListenPort: x.t.Port})
	}
	out.LinkIngress = t.linkIngress(node)
	return out, nil
}

// linkIngress is chainLinkIngressOf (cascade.service.ts:2745-2763).
func (t *topo) linkIngress(node uuid.UUID) []contract.ChainLinkIngress {
	transportsOf := map[string][]string{"vless": {"tcp"}, "shadowsocks": {"tcp", "udp"}, "hy2": {"udp"}, "tuic": {"udp"}}
	type entry struct{ transports, allowFrom []string }
	byPort := map[int]*entry{}
	for _, l := range t.links {
		if l.to != node || l.underlay == "awg" || l.underlay == "gre" {
			continue
		}
		from, ok := t.hosts[l.from]
		if !ok {
			continue
		}
		e := byPort[l.cred.Port]
		if e == nil {
			e = &entry{}
			byPort[l.cred.Port] = e
		}
		for _, x := range transportsOf[l.cred.Protocol] {
			if !slices.Contains(e.transports, x) {
				e.transports = append(e.transports, x)
			}
		}
		if !slices.Contains(e.allowFrom, from) {
			e.allowFrom = append(e.allowFrom, from)
		}
	}
	ports := make([]int, 0, len(byPort))
	for p := range byPort {
		ports = append(ports, p)
	}
	sort.Ints(ports)
	var out []contract.ChainLinkIngress
	for _, p := range ports {
		e := byPort[p]
		var transports []string
		for _, x := range []string{"tcp", "udp"} {
			if slices.Contains(e.transports, x) {
				transports = append(transports, x)
			}
		}
		allow := slices.Clone(e.allowFrom)
		slices.SortFunc(allow, func(a, b string) int { return strings.Compare(a, b) })
		out = append(out, contract.ChainLinkIngress{Port: p, Transports: transports, AllowFrom: allow})
	}
	return out
}
