// Package cascadeconfig renders the xray side of a cascade for one node: the link
// listener, the legs out, the rules that send each direction its way, and on an
// entry under a chain the hand-over to the chain process over loopback socks
// (cascade.config.ts:920-2148). Pure: everything arrives in the input. Objects are
// maps, and equality with the old renderer is that of canonicalJson.
package cascadeconfig

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

// Obj is a JSON object of the fragments.
type Obj = map[string]any

const (
	// LinkPortBase is where the link ports start (LINK_PORT_BASE).
	LinkPortBase    = 24000
	linkInTag       = "cascade-link-in"
	linkOutTag      = "cascade-link-out"
	directTag       = "direct"
	balancerTag     = "auto"
	autoBalancerTag = "bal-auto"
	probeInterval   = "1m"
	chainAutoTag    = 0
	chainSocksBase  = 26000
	visionFlow      = "xtls-rprx-vision"
	roleEntry       = "entry"
	roleTransit     = "transit"
	roleExit        = "exit"
)

// HopConfig is one node's fragments (HopConfig).
type HopConfig struct {
	NodeID          string   `json:"nodeId"`
	Position        int      `json:"position"`
	Role            string   `json:"role"`
	Inbounds        []Obj    `json:"inbounds"`
	Outbounds       []Obj    `json:"outbounds"`
	RoutingRules    []Obj    `json:"routingRules"`
	LinkIngressPort *int     `json:"linkIngressPort,omitempty"`
	LinkAllowFrom   []string `json:"linkAllowFrom,omitempty"`
	Observatory     Obj      `json:"observatory,omitempty"`
	Balancers       []Obj    `json:"balancers,omitempty"`
}

// HopInput is a hop of a pre-v4 cascade (CascadeConfigHopInput).
type HopInput struct {
	NodeID   string `json:"nodeId"`
	Position int    `json:"position"`
	NodeHost string `json:"nodeHost"`
}

// Policy is a route policy drawn at an entry (CascadePolicy).
type Policy struct {
	Ordinal       int      `json:"ordinal"`
	DirectDomains []string `json:"directDomains"`
	BlockDomains  []string `json:"blockDomains"`
}

// Position is a step of a v4 cascade and its pool.
type Position struct {
	Position int      `json:"position"`
	NodeIDs  []string `json:"nodeIds"`
}

// Direction is a way out: a pool, or a named outbound the last step dials.
type Direction struct {
	Tag      int      `json:"tag"`
	NodeIDs  []string `json:"nodeIds"`
	Outbound bool     `json:"-"`
}

// Link is one leg: who dials whom, for which direction (TopologyLinkRow).
type Link struct {
	FromNodeID   string               `json:"fromNodeId"`
	ToNodeID     string               `json:"toNodeId"`
	DirectionTag int                  `json:"directionTag"`
	Cred         chainconfig.LinkCred `json:"cred"`
}

// Topology is the cascade around a node as the v4 builder takes it (TopologyInput).
// EntryUserGate is the tags each user of an xray entry may take; nil is no gate.
type Topology struct {
	Positions          []Position
	Directions         []Direction
	Links              []Link
	Hosts              map[string]string
	Policies           []Policy
	Auto               bool
	ChainSocksPassword *string
	EntryUserGate      map[string]map[int]bool
	// ClosedEntryGate names every allowed user, even if they are all of the
	// current roster. It protects a routing-only update from stale clients.
	ClosedEntryGate bool
	// HandoverBypass means the node policy can route before Chain sees
	// the authenticated account. Mirror its denies at the entry as well.
	HandoverBypass bool
}

// BrokenError is CascadeTopologyBrokenError: a leg to or from a node with no address.
// Nothing is pushed to the node: a half-rendered chain sends users out of the wrong
// country without saying so.
type BrokenError struct {
	NodeID, Detail string
}

func (e *BrokenError) Error() string {
	return fmt.Sprintf("Cascade topology is broken around node %s: %s. Nothing is pushed to this "+
		"node until the cascade is fixed, because a half-rendered chain sends users out of the "+
		"wrong country without saying so.", e.NodeID, e.Detail)
}

// errQuicCell is refuseQuicCell: hy2 and tuic legs are the chain process's only.
func errQuicCell(cred chainconfig.LinkCred) error {
	return fmt.Errorf("link cell %s is drawn by the chain process only; this cascade is still on the "+
		"legacy xray fragments, so the leg cannot be rendered here", cred.Protocol)
}

func quicBlockRule() Obj {
	return Obj{"type": "field", "network": "udp", "port": 443, "outboundTag": "blocked"}
}

func linkSockopt() Obj { return Obj{"tcpCongestion": "bbr", "tcpFastOpen": true} }
func linkMux() Obj     { return Obj{"enabled": true, "concurrency": 8} }
func freedom() Obj     { return Obj{"tag": directTag, "protocol": "freedom"} }

func observatory() Obj {
	return Obj{"subjectSelector": []string{linkOutTag}, "probeURL": chainconfig.ProbeURL, "probeInterval": probeInterval}
}

func leastPing(tag string, selector []string) Obj {
	return Obj{"tag": tag, "selector": selector, "strategy": Obj{"type": "leastPing"}}
}

func vlessLinkInbound(cred chainconfig.LinkCred) Obj {
	client := Obj{"id": cred.UUID}
	stream := Obj{"network": "raw", "security": "none"}
	if r := cred.Reality; r != nil {
		client["flow"] = visionFlow
		stream = Obj{"network": "raw", "security": "reality", "realitySettings": Obj{
			"dest": r.Dest, "serverNames": []string{r.ServerName}, "privateKey": r.PrivateKey, "shortIds": []string{r.ShortID},
		}}
	}
	return Obj{
		"tag": linkInTag, "port": cred.Port, "listen": "0.0.0.0", "protocol": "vless",
		"settings": Obj{"clients": []Obj{client}, "decryption": "none"}, "streamSettings": stream,
	}
}

func vlessLinkOutbound(host string, cred chainconfig.LinkCred) Obj {
	user := Obj{"id": cred.UUID, "encryption": "none"}
	out := Obj{"tag": linkOutTag, "protocol": "vless"}
	if r := cred.Reality; r != nil {
		user["flow"] = visionFlow
		out["streamSettings"] = Obj{"network": "raw", "security": "reality", "sockopt": linkSockopt(), "realitySettings": Obj{
			"serverName": r.ServerName, "publicKey": r.PublicKey, "shortId": r.ShortID, "fingerprint": "firefox",
		}}
	} else {
		out["streamSettings"] = Obj{"network": "raw", "security": "none", "sockopt": linkSockopt()}
		out["mux"] = linkMux()
	}
	out["settings"] = Obj{"vnext": []Obj{{"address": host, "port": cred.Port, "users": []Obj{user}}}}
	return out
}

func ssLinkInbound(cred chainconfig.LinkCred) Obj {
	return Obj{
		"tag": linkInTag, "port": cred.Port, "listen": "0.0.0.0", "protocol": "shadowsocks",
		"settings": Obj{"method": cred.Method, "password": cred.Psk, "network": "tcp,udp"},
	}
}

func ssLinkOutbound(host string, cred chainconfig.LinkCred) Obj {
	return Obj{
		"tag": linkOutTag, "protocol": "shadowsocks",
		"settings":       Obj{"servers": []Obj{{"address": host, "port": cred.Port, "method": cred.Method, "password": cred.Psk}}},
		"streamSettings": Obj{"sockopt": linkSockopt()},
		"mux":            linkMux(),
	}
}

func linkInbound(cred chainconfig.LinkCred) (Obj, error) {
	switch cred.Protocol {
	case "shadowsocks":
		return ssLinkInbound(cred), nil
	case "vless":
		return vlessLinkInbound(cred), nil
	}
	return nil, errQuicCell(cred)
}

// withDialFamily is withXrayDialFamily (dial-family.ts:47-58).
func withDialFamily(o Obj, family int) Obj {
	if family == 0 {
		return o
	}
	out := Obj{}
	for k, v := range o {
		out[k] = v
	}
	stream := Obj{}
	if s, ok := o["streamSettings"].(Obj); ok {
		for k, v := range s {
			stream[k] = v
		}
	}
	sockopt := Obj{}
	if s, ok := stream["sockopt"].(Obj); ok {
		for k, v := range s {
			sockopt[k] = v
		}
	}
	sockopt["domainStrategy"] = "ForceIPv6"
	if family == 4 {
		sockopt["domainStrategy"] = "ForceIPv4"
	}
	stream["sockopt"] = sockopt
	out["streamSettings"] = stream
	return out
}

// linkOutbound pins the dial to the family of selfHost, the address the next hop's
// firewall names.
func linkOutbound(host string, cred chainconfig.LinkCred, selfHost string) (Obj, error) {
	family := chainconfig.DialFamily(selfHost, host)
	switch cred.Protocol {
	case "shadowsocks":
		return withDialFamily(ssLinkOutbound(host, cred), family), nil
	case "vless":
		return withDialFamily(vlessLinkOutbound(host, cred), family), nil
	}
	return nil, errQuicCell(cred)
}

func chainOutTag(directionTag, ordinal int) string {
	base := linkOutTag + "-chain-d" + strconv.Itoa(directionTag)
	if ordinal == 0 {
		return base
	}
	return base + "-p" + strconv.Itoa(ordinal)
}

func dirOutTag(directionTag, idx int) string {
	return linkOutTag + "-d" + strconv.Itoa(directionTag) + "-" + strconv.Itoa(idx)
}

func chainSocksOutbound(directionTag int, password string, ordinal int) Obj {
	return Obj{"tag": chainOutTag(directionTag, ordinal), "protocol": "socks", "settings": Obj{"servers": []Obj{{
		"address": "127.0.0.1", "port": chainSocksBase + directionTag,
		"users": []Obj{{"user": "p" + strconv.Itoa(ordinal), "pass": password}},
	}}}}
}

// handoverOrdinals are the profiles an entry hands over: plain, then each policy.
func handoverOrdinals(policies []Policy) []int {
	ords := make([]int, 0, len(policies))
	for _, p := range policies {
		ords = append(ords, p.Ordinal)
	}
	sort.Ints(ords)
	return append([]int{0}, slices.Compact(ords)...)
}

func linkClientEmail(directionTag int, fromNodeID string) string {
	return "lnk-d" + strconv.Itoa(directionTag) + "-" + fromNodeID
}

// Drawing is which drawing of the cascade a node's xray gets (CascadeXrayDrawing).
type Drawing string

// The three drawings: xray dials the legs, hands them to the chain, or draws none.
const (
	DrawingLegacy   Drawing = "legacy"
	DrawingHandover Drawing = "handover"
	DrawingNone     Drawing = "none"
)

// DrawingOf is cascadeXrayDrawingOf (cascade.config.ts:1348-1354): chain says whether
// the push carries a chain block and userCore the engine of its user core.
func DrawingOf(chain bool, userCore string, legacy bool) Drawing {
	switch {
	case chain && userCore == "xray":
		return DrawingHandover
	case chain:
		return DrawingNone
	case legacy:
		return DrawingLegacy
	}
	return DrawingNone
}

// PolicyOutTag is policyCascadeOutTag: the outbound a node policy rule into a
// direction names in this drawing, false when the drawing has none.
func PolicyOutTag(directionTag int, d Drawing) (string, bool) {
	switch d {
	case DrawingLegacy:
		return dirOutTag(directionTag, 0), true
	case DrawingHandover:
		return chainOutTag(directionTag, 0), true
	case DrawingNone:
	}
	return "", false
}

// policyRules is xrayPolicyRules: one list as a domain rule and an ip rule, each
// behind the gate.
func policyRules(gate Obj, entries []string, outboundTag string, spell func(string) string) []Obj {
	domain, ip := chainconfig.SplitPolicyEntries(entries)
	var out []Obj
	for _, part := range []struct {
		key  string
		list []string
	}{{"domain", domain}, {"ip", ip}} {
		if len(part.list) == 0 {
			continue
		}
		spelled := make([]string, len(part.list))
		for i, e := range part.list {
			spelled[i] = spell(e)
		}
		r := Obj{}
		for k, v := range gate {
			r[k] = v
		}
		r[part.key], r["outboundTag"] = spelled, outboundTag
		out = append(out, r)
	}
	return out
}

func asIs(e string) string { return e }

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ",")
}

// ApplyEntryUserGate is applyEntryUserGate (cascade.config.ts:1430-1473): for every
// tag some user of the entry may not take, its rules carry the users who may, and
// one trap at the end sends the tag to blocked.
func ApplyEntryUserGate(rules []Obj, allowedTagsOf map[string]map[int]bool) []Obj {
	return applyEntryUserGate(rules, allowedTagsOf, false)
}

func applyEntryUserGate(rules []Obj, allowedTagsOf map[string]map[int]bool, explicit bool) []Obj {
	users := make([]string, 0, len(allowedTagsOf))
	for u := range allowedTagsOf {
		users = append(users, u)
	}
	sort.Strings(users)
	tagsOf := func(r Obj) []int {
		s, ok := r["vlessRoute"].(string)
		if !ok {
			return nil
		}
		var out []int
		for _, p := range strings.Split(s, ",") {
			n, _ := strconv.Atoi(strings.TrimSpace(p))
			out = append(out, n)
		}
		return out
	}
	// Who may take each tag drawn here; a nil list is everybody.
	type who struct{ list []string }
	allowed := map[int]*who{}
	for _, r := range rules {
		for _, t := range tagsOf(r) {
			if _, seen := allowed[t]; seen {
				continue
			}
			list := []string{}
			for _, u := range users {
				if allowedTagsOf[u][t] {
					list = append(list, u)
				}
			}
			if !explicit && len(list) == len(users) && len(users) > 0 {
				list = nil
			}
			allowed[t] = &who{list}
		}
	}
	out := make([]Obj, 0, len(rules))
	for _, r := range rules {
		tags := tagsOf(r)
		open := true
		for _, t := range tags {
			open = open && allowed[t].list == nil
		}
		if tags == nil || open {
			out = append(out, r)
			continue
		}
		type group struct {
			tags  []int
			users []string
		}
		var groups []*group
		byKey := map[string]*group{}
		for _, t := range tags {
			list := allowed[t].list
			key := "*"
			if list != nil {
				key = strings.Join(list, ",")
			}
			g := byKey[key]
			if g == nil {
				g = &group{users: list}
				byKey[key] = g
				groups = append(groups, g)
			}
			g.tags = append(g.tags, t)
		}
		for _, g := range groups {
			if g.users != nil && len(g.users) == 0 {
				continue
			}
			nr := Obj{}
			for k, v := range r {
				nr[k] = v
			}
			nr["vlessRoute"] = joinInts(g.tags)
			if g.users != nil {
				nr["user"] = g.users
			}
			out = append(out, nr)
		}
	}
	var gated []int
	for t, w := range allowed {
		if w.list != nil {
			gated = append(gated, t)
		}
	}
	if len(gated) > 0 {
		sort.Ints(gated)
		out = append(out, Obj{"type": "field", "vlessRoute": joinInts(gated), "outboundTag": "blocked"})
	}
	return out
}

// multiClientLinkInbound is the one listener every leg ending on this step shares.
func multiClientLinkInbound(links []Link) Obj {
	first := links[0].Cred
	if first.Protocol == "shadowsocks" {
		clients := []Obj{}
		for _, l := range links {
			if l.Cred.Protocol == "shadowsocks" {
				clients = append(clients, Obj{"email": linkClientEmail(l.DirectionTag, l.FromNodeID), "password": l.Cred.Psk, "method": l.Cred.Method})
			}
		}
		return Obj{
			"tag": linkInTag, "port": first.Port, "listen": "0.0.0.0", "protocol": "shadowsocks",
			"settings": Obj{"clients": clients, "network": "tcp,udp"},
		}
	}
	var vless []Link
	for _, l := range links {
		if l.Cred.Protocol == "vless" {
			vless = append(vless, l)
		}
	}
	var reality *chainconfig.Reality
	shortIDs := []string{}
	for _, l := range vless {
		r := l.Cred.Reality
		if r == nil {
			continue
		}
		if reality == nil {
			reality = r
		}
		if r.ShortID != "" && !slices.Contains(shortIDs, r.ShortID) {
			shortIDs = append(shortIDs, r.ShortID)
		}
	}
	clients := []Obj{}
	for _, l := range vless {
		c := Obj{"id": l.Cred.UUID, "email": linkClientEmail(l.DirectionTag, l.FromNodeID)}
		if reality != nil {
			c["flow"] = visionFlow
		}
		clients = append(clients, c)
	}
	stream := Obj{"network": "raw", "security": "none"}
	if reality != nil {
		stream = Obj{"network": "raw", "security": "reality", "realitySettings": Obj{
			"dest": reality.Dest, "serverNames": []string{reality.ServerName}, "privateKey": reality.PrivateKey, "shortIds": shortIDs,
		}}
	}
	return Obj{
		"tag": linkInTag, "port": first.Port, "listen": "0.0.0.0", "protocol": "vless",
		"settings": Obj{"clients": clients, "decryption": "none"}, "streamSettings": stream,
	}
}

func uniq(xs []string) []string {
	out := []string{}
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// TopologyFragments is buildTopologyFragmentsForNode (cascade.config.ts:1475-1777):
// one node of a v4 cascade, entry, transit or direction alike; nil when the node
// carries no leg.
//
//nolint:gocognit,gocyclo,cyclop,funlen,maintidx // one function in the old code, kept whole to be compared line by line
func TopologyFragments(nodeID string, in Topology) (*HopConfig, error) {
	var incoming, outgoing []Link
	for _, l := range in.Links {
		if l.ToNodeID == nodeID {
			incoming = append(incoming, l)
		}
		if l.FromNodeID == nodeID {
			outgoing = append(outgoing, l)
		}
	}
	posIndex := slices.IndexFunc(in.Positions, func(p Position) bool { return slices.Contains(p.NodeIDs, nodeID) })
	var foreignTags []int
	if posIndex >= 0 && posIndex == len(in.Positions)-1 {
		for _, d := range in.Directions {
			if d.Outbound {
				foreignTags = append(foreignTags, d.Tag)
			}
		}
	}
	if len(incoming) == 0 && len(outgoing) == 0 && len(foreignTags) == 0 {
		return nil, nil
	}
	isEntry := posIndex == 0
	isDirection := slices.ContainsFunc(in.Directions, func(d Direction) bool { return slices.Contains(d.NodeIDs, nodeID) })
	role := roleTransit
	switch {
	case isEntry:
		role = roleEntry
	case isDirection:
		role = roleExit
	}

	inbounds := []Obj{}
	var ingress *int
	var allowFrom []string
	if len(incoming) > 0 {
		port := incoming[0].Cred.Port
		ingress = &port
		for _, l := range incoming {
			host, ok := in.Hosts[l.FromNodeID]
			if !ok {
				return nil, &BrokenError{nodeID, fmt.Sprintf("a link arrives from node %s, which has no address (deleted?), so the "+
					"firewall cannot be told who may dial the link port", l.FromNodeID)}
			}
			allowFrom = append(allowFrom, host)
		}
		inbounds = append(inbounds, multiClientLinkInbound(incoming))
	}

	handover := isEntry && in.ChainSocksPassword != nil
	password := ""
	if handover {
		password = *in.ChainSocksPassword
	}
	outbounds := []Obj{}
	byDirection := map[int][]string{}
	perDir := map[int]int{}
	for _, l := range outgoing {
		host, ok := in.Hosts[l.ToNodeID]
		if !ok {
			return nil, &BrokenError{nodeID, fmt.Sprintf("direction %d goes through node %s, which has no address (deleted?)", l.DirectionTag, l.ToNodeID)}
		}
		if handover {
			if _, done := byDirection[l.DirectionTag]; done {
				continue
			}
			for _, o := range handoverOrdinals(in.Policies) {
				outbounds = append(outbounds, chainSocksOutbound(l.DirectionTag, password, o))
			}
			byDirection[l.DirectionTag] = []string{chainOutTag(l.DirectionTag, 0)}
			continue
		}
		idx := perDir[l.DirectionTag]
		perDir[l.DirectionTag] = idx + 1
		tag := dirOutTag(l.DirectionTag, idx)
		ob, err := linkOutbound(host, l.Cred, in.Hosts[nodeID])
		if err != nil {
			return nil, err
		}
		ob["tag"] = tag
		outbounds = append(outbounds, ob)
		byDirection[l.DirectionTag] = append(byDirection[l.DirectionTag], tag)
	}
	for _, tag := range foreignTags {
		if !handover {
			return nil, &BrokenError{nodeID, fmt.Sprintf("direction %d goes out through a named outbound, which only the chain process draws", tag)}
		}
		for _, o := range handoverOrdinals(in.Policies) {
			outbounds = append(outbounds, chainSocksOutbound(tag, password, o))
		}
		byDirection[tag] = []string{chainOutTag(tag, 0)}
	}
	outbounds = append(outbounds, freedom())

	rules := []Obj{}
	var balancers []Obj
	needsObservatory := false
	hop := &HopConfig{NodeID: nodeID, Role: role, Inbounds: inbounds, LinkIngressPort: ingress}
	if len(allowFrom) > 0 {
		hop.LinkAllowFrom = uniq(allowFrom)
	}

	if role == roleExit {
		hop.Position = len(in.Positions)
		hop.Outbounds = []Obj{freedom()}
		hop.RoutingRules = []Obj{{"type": "field", "inboundTag": []string{linkInTag}, "outboundTag": directTag}}
		return hop, nil
	}

	if isEntry {
		rules = append(rules, quicBlockRule())
	}
	if isEntry && (!handover || in.HandoverBypass) {
		for _, p := range in.Policies {
			var tags []int
			for _, d := range in.Directions {
				tags = append(tags, topology.RouteTag(p.Ordinal, d.Tag-1))
			}
			if in.Auto && len(byDirection) > 1 {
				tags = append(tags, topology.AutoRouteTag(p.Ordinal))
			}
			gate := Obj{"type": "field", "vlessRoute": joinInts(tags)}
			rules = append(rules, policyRules(gate, p.BlockDomains, "blocked", routing.XrayGeoEntry)...)
			// Direct exceptions still execute inside Chain. Copying those permits
			// here could skip a downstream block after resolving the destination.
			if !handover {
				rules = append(rules, policyRules(gate, p.DirectDomains, directTag, routing.XrayGeoEntry)...)
			}
		}
	}

	dirTags := make([]int, 0, len(byDirection))
	for t := range byDirection {
		dirTags = append(dirTags, t)
	}
	sort.Ints(dirTags)
	for _, directionTag := range dirTags {
		tags := byDirection[directionTag]
		target := func(r Obj) Obj {
			if len(tags) > 1 {
				r["balancerTag"] = "bal-d" + strconv.Itoa(directionTag)
			} else {
				r["outboundTag"] = tags[0]
			}
			return r
		}
		if len(tags) > 1 {
			balancers = append(balancers, leastPing("bal-d"+strconv.Itoa(directionTag), tags))
			needsObservatory = true
		}
		switch {
		case isEntry && handover:
			for _, o := range handoverOrdinals(in.Policies) {
				rules = append(rules, Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.RouteTag(o, directionTag-1)), "outboundTag": chainOutTag(directionTag, o)})
			}
		case isEntry:
			routeTags := []int{topology.RouteTag(0, directionTag-1)}
			for _, p := range in.Policies {
				routeTags = append(routeTags, topology.RouteTag(p.Ordinal, directionTag-1))
			}
			rules = append(rules, target(Obj{"type": "field", "vlessRoute": joinInts(routeTags)}))
		default:
			users := []string{}
			for _, l := range in.Links {
				if l.ToNodeID == nodeID && l.DirectionTag == directionTag {
					users = append(users, linkClientEmail(l.DirectionTag, l.FromNodeID))
				}
			}
			rules = append(rules, target(Obj{"type": "field", "user": users}))
		}
	}

	if isEntry && in.Auto && len(byDirection) > 1 {
		autoTags := []int{topology.AutoRouteTag(0)}
		for _, p := range in.Policies {
			autoTags = append(autoTags, topology.AutoRouteTag(p.Ordinal))
		}
		if handover {
			for _, o := range handoverOrdinals(in.Policies) {
				outbounds = append(outbounds, chainSocksOutbound(chainAutoTag, password, o))
				rules = append(rules, Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.AutoRouteTag(o)), "network": "tcp,udp", "outboundTag": chainOutTag(chainAutoTag, o)})
			}
		} else {
			balancers = append(balancers, leastPing(autoBalancerTag, []string{linkOutTag}))
			needsObservatory = true
			rules = append(rules, Obj{"type": "field", "vlessRoute": joinInts(autoTags), "network": "tcp,udp", "balancerTag": autoBalancerTag})
		}
	}

	if isEntry && in.EntryUserGate != nil {
		rules = applyEntryUserGate(rules, in.EntryUserGate, in.ClosedEntryGate)
	}

	hop.Position = len(in.Positions)
	if posIndex >= 0 {
		hop.Position = posIndex
	}
	hop.Outbounds, hop.RoutingRules, hop.Balancers = outbounds, rules, balancers
	if needsObservatory {
		hop.Observatory = observatory()
	}
	return hop, nil
}

// errMissingCred is a hop with no credential for its leg.
var errMissingCred = errors.New("a cascade leg has no stored credential")

// ChainConfigs is buildCascadeConfigs (cascade.config.ts:1859-1920): a pre-v4 chain,
// one hop after another; creds[i] is the leg from hop i to hop i+1.
func ChainConfigs(hops []HopInput, creds []chainconfig.LinkCred, policies []Policy) ([]HopConfig, error) {
	sorted := slices.Clone(hops)
	sort.SliceStable(sorted, func(a, b int) bool { return sorted[a].Position < sorted[b].Position })
	n := len(sorted)
	out := make([]HopConfig, 0, n)
	for i, hop := range sorted {
		role := roleTransit
		switch i {
		case 0:
			role = roleEntry
		case n - 1:
			role = roleExit
		}
		var linkIn, linkOut *chainconfig.LinkCred
		if i > 0 && i-1 < len(creds) {
			linkIn = &creds[i-1]
		}
		if i < n-1 && i < len(creds) {
			linkOut = &creds[i]
		}
		h := HopConfig{NodeID: hop.NodeID, Position: hop.Position, Role: role, Inbounds: []Obj{}, Outbounds: []Obj{}}
		if linkIn != nil {
			ib, err := linkInbound(*linkIn)
			if err != nil {
				return nil, err
			}
			h.Inbounds = append(h.Inbounds, ib)
			port := linkIn.Port
			h.LinkIngressPort, h.LinkAllowFrom = &port, []string{sorted[i-1].NodeHost}
		}
		if linkOut != nil {
			ob, err := linkOutbound(sorted[i+1].NodeHost, *linkOut, hop.NodeHost)
			if err != nil {
				return nil, err
			}
			h.Outbounds = append(h.Outbounds, ob)
		}
		h.Outbounds = append(h.Outbounds, freedom())
		switch role {
		case roleEntry:
			h.RoutingRules = []Obj{quicBlockRule()}
			for _, p := range policies {
				gate := Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.RouteTag(p.Ordinal, 0))}
				h.RoutingRules = append(h.RoutingRules, policyRules(gate, p.BlockDomains, "blocked", asIs)...)
				h.RoutingRules = append(h.RoutingRules, policyRules(gate, p.DirectDomains, directTag, asIs)...)
			}
			h.RoutingRules = append(h.RoutingRules, Obj{"type": "field", "network": "tcp,udp", "outboundTag": linkOutTag})
		case roleTransit:
			h.RoutingRules = []Obj{{"type": "field", "inboundTag": []string{linkInTag}, "outboundTag": linkOutTag}}
		default:
			h.RoutingRules = []Obj{{"type": "field", "inboundTag": []string{linkInTag}, "outboundTag": directTag}}
		}
		out = append(out, h)
	}
	return out, nil
}

// BalancerConfigs is buildBalancerCascadeConfigs (cascade.config.ts:2052-2148): one
// entry that dials every exit and lets leastPing choose; creds[i] is the leg to
// exits[i].
func BalancerConfigs(entry HopInput, exits []HopInput, creds []chainconfig.LinkCred, policies []Policy) ([]HopConfig, error) {
	if len(creds) < len(exits) {
		return nil, errMissingCred
	}
	outbounds := []Obj{}
	for i, ex := range exits {
		ob, err := linkOutbound(ex.NodeHost, creds[i], entry.NodeHost)
		if err != nil {
			return nil, err
		}
		ob["tag"] = linkOutTag + "-" + strconv.Itoa(i)
		outbounds = append(outbounds, ob)
	}
	outbounds = append(outbounds, freedom())
	rules := []Obj{quicBlockRule()}
	for i := range exits {
		rules = append(rules, Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.RouteTag(0, i)), "network": "tcp,udp", "outboundTag": linkOutTag + "-" + strconv.Itoa(i)})
	}
	for _, p := range policies {
		for i := range exits {
			gate := Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.RouteTag(p.Ordinal, i))}
			rules = append(rules, policyRules(gate, p.BlockDomains, "blocked", asIs)...)
			rules = append(rules, policyRules(gate, p.DirectDomains, directTag, asIs)...)
			rules = append(rules, Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.RouteTag(p.Ordinal, i)), "network": "tcp,udp", "outboundTag": linkOutTag + "-" + strconv.Itoa(i)})
		}
	}
	for _, p := range policies {
		gate := Obj{"type": "field", "vlessRoute": strconv.Itoa(topology.AutoRouteTag(p.Ordinal))}
		rules = append(rules, policyRules(gate, p.BlockDomains, "blocked", asIs)...)
		rules = append(rules, policyRules(gate, p.DirectDomains, directTag, asIs)...)
	}
	rules = append(rules, Obj{"type": "field", "network": "tcp,udp", "balancerTag": balancerTag})
	out := []HopConfig{{
		NodeID: entry.NodeID, Position: entry.Position, Role: roleEntry, Inbounds: []Obj{}, Outbounds: outbounds, RoutingRules: rules,
		Observatory: observatory(), Balancers: []Obj{leastPing(balancerTag, []string{linkOutTag})},
	}}
	for i, ex := range exits {
		ib, err := linkInbound(creds[i])
		if err != nil {
			return nil, err
		}
		port := creds[i].Port
		out = append(out, HopConfig{
			NodeID: ex.NodeID, Position: ex.Position, Role: roleExit, Inbounds: []Obj{ib}, Outbounds: []Obj{freedom()},
			RoutingRules:    []Obj{{"type": "field", "inboundTag": []string{linkInTag}, "outboundTag": directTag}},
			LinkIngressPort: &port, LinkAllowFrom: []string{entry.NodeHost},
		})
	}
	return out, nil
}
