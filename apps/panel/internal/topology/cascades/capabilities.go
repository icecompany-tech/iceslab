package cascades

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

// CapabilityError describes a cascade that cannot be drawn using the facts
// last observed on its nodes or the currently stored named outbounds.
type CapabilityError struct {
	Status int
	Body   map[string]any
}

func (e *CapabilityError) Error() string {
	message, _ := e.Body["message"].(string)
	return message
}

func capabilityRefusal(status int, code, message string, fields map[string]any) error {
	fields["error"], fields["message"] = code, message
	return &CapabilityError{Status: status, Body: fields}
}

func directionOutbounds(req TopologyMaterialRequest) []uuid.UUID {
	var ids []uuid.UUID
	for _, d := range req.Directions {
		if d.OutboundID != nil && !slices.Contains(ids, *d.OutboundID) {
			ids = append(ids, *d.OutboundID)
		}
	}
	return ids
}

type cascadeCapabilities map[uuid.UUID]fleet.CascadeCapability

func checkOutboundTypes(outboundIDs []uuid.UUID, outboundTypes map[uuid.UUID]string) error {
	for _, id := range outboundIDs {
		kind, found := outboundTypes[id]
		switch {
		case !found:
			return capabilityRefusal(400, "NAMED_OUTBOUND_NOT_FOUND",
				fmt.Sprintf("Named outbound %s does not exist, so no direction can go out through it", id),
				map[string]any{"outboundId": id})
		case kind != "vless" && kind != "socks":
			return capabilityRefusal(409, "NAMED_OUTBOUND_TYPE_NOT_FOR_DIRECTION",
				fmt.Sprintf("A cascade direction goes out through vless or socks, and this outbound is %s.", kind),
				map[string]any{"outboundId": id, "type": kind})
		}
	}
	return nil
}

func (facts cascadeCapabilities) checkEntryAndExits(req TopologyMaterialRequest, hasNamedExit bool) error {
	if hasNamedExit && len(req.Positions) != 0 {
		last := slices.MaxFunc(req.Positions, func(a, b input.Position) int { return cmp.Compare(a.Position, b.Position) })
		if conflicts := facts.chainConflicts(last.NodeIDs); len(conflicts) > 0 {
			message := "A named outbound is drawn by the chain process of the nodes on the last position, and these cannot run one: " +
				formatChainConflicts(conflicts) + ". Install sing-box on them (bootstrap-singbox.sh), or put the direction on our nodes."
			return capabilityRefusal(409, "NAMED_OUTBOUND_NEEDS_CHAIN", message, map[string]any{"conflicts": conflicts})
		}
	}
	return facts.checkEntryXray(req)
}

func (f cascadeCapabilities) checkEntryXray(req TopologyMaterialRequest) error {
	_, _, folded := legacyProjection(req.Positions, req.Directions)
	if !req.Enabled || (folded && req.Mode != "balancer") {
		return nil
	}
	entry := entryPosition(req).NodeIDs
	for _, hop := range req.Hops {
		if hop.Position == 0 {
			entry = []uuid.UUID{hop.NodeID}
			break
		}
	}
	const minimum = "25.9.5"
	for _, id := range entry {
		node := f[id]
		if node.XrayVersion == "" || versionAtLeast(node.XrayVersion, minimum) {
			continue
		}
		message := fmt.Sprintf("Entry node %q runs xray %s; enabling a balancer cascade needs xray >= %s so exit selection (vlessRoute) works. Upgrade the entry node's xray, or keep the cascade disabled.",
			node.Name, node.XrayVersion, minimum)
		return capabilityRefusal(409, "ENTRY_CORE_TOO_OLD", message, map[string]any{
			"nodeName": node.Name, "coreVersion": node.XrayVersion, "minVersion": minimum,
		})
	}
	return nil
}

func entryPosition(req TopologyMaterialRequest) input.Position {
	for _, p := range req.Positions {
		if p.Position == 0 {
			return p
		}
	}
	return input.Position{}
}

// Match Fastify's numeric dotted comparison, including suffixes on a part.
func versionAtLeast(version, minimum string) bool {
	actual := strings.Split(version, ".")
	required := strings.Split(minimum, ".")
	for i := range max(len(actual), len(required)) {
		got, want := versionPart(actual, i), versionPart(required, i)
		if got != want {
			return got > want
		}
	}
	return true
}

func versionPart(parts []string, i int) int64 {
	if i >= len(parts) {
		return 0
	}
	return numericPrefix(parts[i])
}

func numericPrefix(part string) int64 {
	part = strings.TrimSpace(part)
	start := 0
	if strings.HasPrefix(part, "+") || strings.HasPrefix(part, "-") {
		start++
	}
	end := start
	for end < len(part) && part[end] >= '0' && part[end] <= '9' {
		end++
	}
	if end == start {
		return 0
	}
	n, _ := strconv.ParseInt(part[:end], 10, 64)
	return n
}

type chainConflict struct {
	NodeName string   `json:"nodeName"`
	Engines  []string `json:"engines"`
}

func (f cascadeCapabilities) chainConflicts(ids []uuid.UUID) []chainConflict {
	var conflicts []chainConflict
	for _, id := range ids {
		if node := f[id]; !canCarry(node, "singbox") {
			conflicts = append(conflicts, chainConflict{NodeName: node.Name, Engines: node.Engines})
		}
	}
	slices.SortFunc(conflicts, func(a, b chainConflict) int { return cmp.Compare(a.NodeName, b.NodeName) })
	return conflicts
}

func reported(engines []string) string {
	if len(engines) == 0 {
		return "no engines"
	}
	return "only " + strings.Join(engines, ", ")
}

func formatChainConflicts(conflicts []chainConflict) string {
	items := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		items = append(items, fmt.Sprintf("node %q reports %s", c.NodeName, reported(c.Engines)))
	}
	return strings.Join(items, "; ")
}

func canCarry(node fleet.CascadeCapability, carriers ...string) bool {
	if node.ChainRunning || node.Engines == nil || (node.ChainKnown && node.ChainEngine == "") {
		return true
	}
	for _, engine := range carriers {
		if slices.Contains(node.Engines, engine) {
			return true
		}
	}
	return false
}

func (f cascadeCapabilities) checkLegs(req TopologyMaterialRequest) error {
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil {
		return err
	}
	if err := f.checkCellCarriage(req, legs); err != nil {
		return err
	}
	if err := f.checkUnderlayFor(legs, GREProductionAdmitted && verifiedGREPair(req, legs)); err != nil {
		return err
	}
	entry := entryPosition(req)
	if entry.EntryProtocol == nil || (*entry.EntryProtocol != "hysteria" && *entry.EntryProtocol != "amneziawg") {
		return nil
	}
	conflicts := f.chainConflicts(entry.NodeIDs)
	if len(conflicts) == 0 {
		return nil
	}
	message := fmt.Sprintf("A %s entry hands every user to the chain process on the same node, and these entry nodes cannot run one: %s. Install sing-box on them (bootstrap-singbox.sh) or keep the entry on xray.",
		*entry.EntryProtocol, formatChainConflicts(conflicts))
	return capabilityRefusal(409, "ENTRY_CANNOT_CHAIN", message, map[string]any{"conflicts": conflicts})
}

type cellConflict struct {
	chainConflict
	Cell        string `json:"cell"`
	ChainEngine string `json:"chainEngine,omitempty"`
}

func (f cascadeCapabilities) checkCellCarriage(req TopologyMaterialRequest, legs []legPlan) error {
	if len(legs) == 0 {
		return nil
	}
	type receivingCell struct {
		node uuid.UUID
		cell string
	}
	seen := make(map[receivingCell]struct{})
	refusedNodes := make(map[uuid.UUID]struct{})
	var conflicts []cellConflict
	for _, leg := range legs {
		id := leg.key.pair.to
		key := receivingCell{id, leg.cell}
		if _, found := seen[key]; found {
			continue
		}
		seen[key] = struct{}{}
		node := f[id]
		carriers := []string{"singbox"}
		switch {
		case node.ChainEngine != "":
			carriers = []string{node.ChainEngine}
		case leg.cell == "vless" || leg.cell == "shadowsocks":
			carriers = append(carriers, "xray")
		}
		if canCarry(node, carriers...) {
			continue
		}
		if _, found := refusedNodes[id]; node.ChainEngine != "" && found {
			continue
		}
		refusedNodes[id] = struct{}{}
		conflicts = append(conflicts, newCellConflict(node, leg.cell))
	}
	for _, id := range topologyMembers(req) {
		node := f[id]
		if _, found := refusedNodes[id]; !found && node.ChainEngine != "" && !canCarry(node, "singbox") {
			conflicts = append(conflicts, newCellConflict(node, "any"))
		}
	}
	return cellRefusal(conflicts)
}

func newCellConflict(node fleet.CascadeCapability, cell string) cellConflict {
	return cellConflict{chainConflict: chainConflict{NodeName: node.Name, Engines: node.Engines}, Cell: cell, ChainEngine: node.ChainEngine}
}

func cellRefusal(conflicts []cellConflict) error {
	if len(conflicts) == 0 {
		return nil
	}
	items := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		if c.ChainEngine != "" {
			engine := c.ChainEngine
			if engine == "singbox" {
				engine = "sing-box"
			}
			items = append(items, fmt.Sprintf("node %q has no %s, and its agent carries every leg through the chain process, which runs it", c.NodeName, engine))
		} else {
			items = append(items, fmt.Sprintf("node %q would receive a %s leg but reports %s", c.NodeName, c.Cell, reported(c.Engines)))
		}
	}
	message := "Some nodes of this cascade cannot terminate the link cell chosen for them: " + strings.Join(items, "; ") +
		". The chain process that carries the legs is sing-box: install sing-box on those nodes (bootstrap-singbox.sh from the node page), or, on a node with an older agent, choose vless or shadowsocks, which its xray can end."
	return capabilityRefusal(409, "CELL_NOT_CARRIED", message, map[string]any{"conflicts": conflicts})
}

func (f cascadeCapabilities) checkUnderlay(legs []legPlan) error {
	return f.checkUnderlayFor(legs, false)
}

func (f cascadeCapabilities) checkUnderlayFor(legs []legPlan, admitGRE bool) error {
	if err := f.checkGRE(legs, admitGRE); err != nil {
		return err
	}
	seen := make(map[uuid.UUID]struct{})
	var names []string
	for _, leg := range legs {
		if !leg.awg {
			continue
		}
		for _, id := range []uuid.UUID{leg.key.pair.from, leg.key.pair.to} {
			if _, found := seen[id]; !found && f[id].AWGMissing {
				names = append(names, f[id].Name)
				seen[id] = struct{}{}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	message := "These nodes would raise an AmneziaWG tunnel under a cascade leg and report AmneziaWG as not installed: " +
		strings.Join(names, ", ") + ". Install it on them (bootstrap-amneziawg.sh) or keep those legs direct."
	return capabilityRefusal(409, "LINK_UNDERLAY_NOT_ON_NODE", message, map[string]any{"nodeNames": names})
}

func (f cascadeCapabilities) checkGRE(legs []legPlan, admitted bool) error {
	peers, err := planGREPairs(legs)
	if err != nil {
		return err
	}
	for _, peer := range peers {
		pair := peer.pair
		fields := map[string]any{"underlay": "gre", "fromNodeId": pair.from, "toNodeId": pair.to}
		if !f[pair.from].GRETunnelV1 || !f[pair.to].GRETunnelV1 ||
			(admitted && (!NodeCanApplyGRE(f[pair.from]) || !NodeCanApplyGRE(f[pair.to]))) {
			return capabilityRefusal(409, "LINK_UNDERLAY_NOT_ON_NODE", "Both agents must report GRE support.", fields)
		}
	}
	if !admitted {
		return refuseGREApply(peers)
	}
	for _, leg := range legs {
		if leg.greMTU > 0 && !grePairCanApply(f, leg.key.pair, leg.cell) {
			pair := leg.key.pair
			return capabilityRefusal(409, "GRE_PROTOCOL_NOT_ON_NODE", "Both agents must report GRE multiprotocol support for this link protocol.",
				map[string]any{"underlay": "gre", "linkProtocol": leg.cell, "fromNodeId": pair.from, "toNodeId": pair.to})
		}
	}
	return nil
}

func requireGREMaterials(req TopologyMaterialRequest, legs []legPlan) error {
	if GREProductionAdmitted && verifiedGREPair(req, legs) {
		return nil
	}
	peers, err := planGREPairs(legs)
	if err != nil {
		return err
	}
	return refuseGREApply(peers)
}

func refuseGREApply(peers []grePairPlan) error {
	if len(peers) == 0 {
		return nil
	}
	pair := peers[0].pair
	return capabilityRefusal(409, "GRE_MATERIAL_UNAVAILABLE", "GRE tunnel material cannot be applied by this panel.", map[string]any{
		"underlay": "gre", "fromNodeId": pair.from, "toNodeId": pair.to,
	})
}
