package render

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/packages/contract"
)

// EntryDrawing renders the complete routing rules and node policy for a
// native Xray entry. All reads must share the caller's snapshot. Nil means
// that the renderer cannot prove the entry is prepared for a routing edit.
func (r *Renderer) EntryDrawing(ctx context.Context, node uuid.UUID) (*contract.EntryDrawing, error) {
	if r.chain == nil {
		return nil, nil
	}
	live, found, err := r.chain.Nodes.Live(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("entry node: %w", err)
	}
	if !found || live.Status == "disabled" {
		return nil, nil
	}
	top, err := r.readTopology(ctx, node)
	if err != nil {
		return nil, err
	}
	if top == nil || len(top.positions) == 0 || top.positions[0].Position != 0 ||
		!slices.Contains(top.positions[0].NodeIDs, node) || chainOnlyEntry(top.entryProtocol) {
		return nil, nil
	}
	mode, chain, err := r.entryDrawingMode(ctx, node, live, top)
	if err != nil || mode == cascadeconfig.DrawingNone {
		return nil, err
	}
	var password *string
	if chain != nil {
		password = &chain.SocksPassword
	}
	in, err := r.xrayTopology(ctx, node, top, password)
	if err != nil || in.EntryUserGate == nil {
		return nil, err
	}
	in.ClosedEntryGate = true
	hop, err := cascadeconfig.TopologyFragments(node.String(), in)
	if err != nil {
		return nil, fmt.Errorf("entry routing: %w", err)
	}
	if !hasEntryTrap(hop) {
		return nil, nil
	}
	fragments, err := wire(hop)
	if err != nil {
		return nil, err
	}
	base, err := contract.EntryBaseDigest(string(mode), fragments, chain)
	if err != nil {
		return nil, fmt.Errorf("entry base digest: %w", err)
	}
	rules, err := marshal(hop.RoutingRules)
	if err != nil {
		return nil, err
	}
	explained, err := r.Explain(ctx, node, mode)
	if err != nil {
		return nil, err
	}
	var policy json.RawMessage
	if explained.Policy != nil {
		policy, err = marshal(explained.Policy)
		if err != nil {
			return nil, err
		}
	}
	return &contract.EntryDrawing{Mode: string(mode), BaseDigest: base, RoutingRules: rules, Policy: policy}, nil
}

func (r *Renderer) entryDrawingMode(ctx context.Context, node uuid.UUID, live fleet.NodeRow, top *topo) (cascadeconfig.Drawing, *contract.NodeChain, error) {
	const none = cascadeconfig.DrawingNone
	bindings, err := r.pushed.Bindings(ctx, node)
	if err != nil {
		return none, nil, fmt.Errorf("entry bindings: %w", err)
	}
	if !slices.ContainsFunc(bindings, nativeXray) {
		return none, nil, nil
	}
	if !chainRunning(live.ChainStatus) {
		// An acknowledged handover that has not reported running must prepare
		// its chain first. Legacy fragments ride on the first xray binding.
		first := slices.IndexFunc(bindings, func(b catalog.PushedBinding) bool { return b.Protocol == "xray" })
		if live.ChainSentAt != nil || !nativeXray(bindings[first]) {
			return none, nil, nil
		}
		moot, err := r.legacyMoot(ctx, node, top)
		if err != nil || moot {
			return none, nil, err
		}
		return cascadeconfig.DrawingLegacy, nil, nil
	}

	facts, found, err := r.nodes.RenderFacts(ctx, node)
	if err != nil {
		return none, nil, fmt.Errorf("entry render facts: %w", err)
	}
	if !found || facts.Deleted || facts.Status == "disabled" {
		return none, nil, nil
	}
	chain, err := r.chainFor(ctx, node, facts, bindings)
	var missing *MaterialMissing
	if errors.As(err, &missing) {
		return none, nil, nil
	}
	if err != nil {
		return none, nil, err
	}
	if chain == nil || chain.UserCore == nil || chain.UserCore.Engine != "xray" {
		return none, nil, nil
	}
	return cascadeconfig.DrawingHandover, chain, nil
}

func nativeXray(b catalog.PushedBinding) bool {
	return b.Protocol == "xray" && (b.Engine == nil || *b.Engine == "" || *b.Engine == "xray")
}

func hasEntryTrap(hop *cascadeconfig.HopConfig) bool {
	if hop == nil || len(hop.RoutingRules) == 0 {
		return false
	}
	last := hop.RoutingRules[len(hop.RoutingRules)-1]
	tags, _ := last["vlessRoute"].(string)
	return tags != "" && last["outboundTag"] == "blocked" && last["user"] == nil
}

func chainRunning(raw []byte) bool {
	var status struct {
		Running bool `json:"running"`
	}
	return json.Unmarshal(raw, &status) == nil && status.Running
}
