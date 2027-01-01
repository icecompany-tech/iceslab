package render

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/packages/contract"
)

// NotDrawnReason is why a rule of the node's policy does not reach the node
// (PolicyNotDrawnReason).
type NotDrawnReason string

// The four reasons.
const (
	LostCondition       NotDrawnReason = "lost-condition"
	DirectionNotDialled NotDrawnReason = "direction-not-dialled"
	NoCascadeDrawing    NotDrawnReason = "no-cascade-drawing"
	NobodyMayTake       NotDrawnReason = "nobody-may-take"
)

// RuleNotDrawn identifies a requested action that could not be drawn.
// An unavailable direction may still have a denial for its entry users.
type RuleNotDrawn struct {
	RuleID uuid.UUID      `json:"ruleId"`
	Reason NotDrawnReason `json:"reason"`
}

// Explained is the policy as the push sends it, nil when the node runs none, and
// every rule left out with why; Ungated are the rules into a cascade drawn for
// everybody because the entry cannot tell its users apart.
type Explained struct {
	Policy   *contract.NodePolicy
	NotDrawn []RuleNotDrawn
	Ungated  []uuid.UUID
}

// usersForDirection is usersForDirection (node-policies.service.ts:366-371): whoever
// may take any tag of the direction, sorted.
func usersForDirection(allowed map[string]map[int]bool, direction int) []string {
	var out []string
	for u, tags := range allowed {
		for t := range tags {
			if d, ok := topology.DirectionOfRouteTag(t); ok && d == direction {
				out = append(out, u)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// Explain is explainPolicyForNode (node-policies.service.ts:387-505): ONE loop for
// the push and for the read that shows which rules do not act here.
//
//nolint:gocognit,cyclop,funlen // one loop of the old code, kept whole to be compared line by line
func (r *Renderer) Explain(ctx context.Context, node uuid.UUID, drawing cascadeconfig.Drawing) (Explained, error) {
	out := Explained{NotDrawn: []RuleNotDrawn{}, Ungated: []uuid.UUID{}}
	stored, has, err := r.chain.Topology.NodePolicyRules(ctx, node)
	if err != nil {
		return out, fmt.Errorf("node policy: %w", err)
	}
	if !has {
		return out, nil
	}
	gates := map[uuid.UUID]subscribers.Gate{}
	rules := []contract.NodePolicyRule{}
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
			out.NotDrawn = append(out.NotDrawn, RuleNotDrawn{rule.ID, LostCondition})
			continue
		}
		match := contract.NodePolicyMatch{Domain: domain, IP: ip, Port: port, Protocol: protocol}
		if rule.MatchNetwork != nil {
			match.Network = *rule.MatchNetwork
		}
		if rule.ActionKind != contract.PolicyActionCascade {
			rules = append(rules, contract.NodePolicyRule{Match: match, Action: contract.NodePolicyAction{Kind: rule.ActionKind}})
			continue
		}
		if rule.DirectionTag == nil || rule.DirectionCascadeID == nil {
			out.NotDrawn = append(out.NotDrawn, RuleNotDrawn{rule.ID, DirectionNotDialled})
			continue
		}
		legs, err := r.chain.Topology.LegsFrom(ctx, *rule.DirectionCascadeID, node, *rule.DirectionTag)
		if err != nil {
			return out, fmt.Errorf("legs: %w", err)
		}
		exit, ok := cascadeconfig.PolicyOutTag(int(*rule.DirectionTag), drawing)
		gate, asked := gates[*rule.DirectionCascadeID]
		if !asked {
			if gate, err = r.chain.Gates.EntryGate(ctx, node, *rule.DirectionCascadeID); err != nil {
				return out, fmt.Errorf("entry gate: %w", err)
			}
			gates[*rule.DirectionCascadeID] = gate
		}
		if legs != 1 || !ok {
			reason := DirectionNotDialled
			if legs == 1 {
				reason = NoCascadeDrawing
			}
			out.NotDrawn = append(out.NotDrawn, RuleNotDrawn{rule.ID, reason})
			// A later, broader rule must not take traffic intended for
			// this direction. Never infer an audience from a missing gate.
			if gate.Kind == subscribers.GateByPeople {
				if users := usersForDirection(gate.AllowedTagsOf, int(*rule.DirectionTag)); len(users) > 0 {
					rules = append(rules, contract.NodePolicyRule{Match: match, Action: contract.NodePolicyAction{Kind: contract.PolicyActionBlockUsers, Users: users}})
				}
			}
			continue
		}
		if gate.Kind == subscribers.GateUngated {
			out.Ungated = append(out.Ungated, rule.ID)
		}
		if gate.Kind != subscribers.GateByPeople {
			rules = append(rules, contract.NodePolicyRule{Match: match, Action: contract.NodePolicyAction{Kind: contract.PolicyActionCascade, Exit: exit}})
			continue
		}
		users := usersForDirection(gate.AllowedTagsOf, int(*rule.DirectionTag))
		if len(users) == 0 {
			out.NotDrawn = append(out.NotDrawn, RuleNotDrawn{rule.ID, NobodyMayTake})
			continue
		}
		rules = append(rules, contract.NodePolicyRule{Match: match, Action: contract.NodePolicyAction{Kind: contract.PolicyActionCascade, Exit: exit, Users: users}})
	}
	out.Policy = &contract.NodePolicy{Rules: rules}
	return out, nil
}

// PolicyDrawing is cascadeXrayDrawingForNode and the explanation by it
// (inbounds.queue.ts:201-204, nodes.routes.ts:367-379): the drawing a push gives the
// node's xray, from its chain block and, without one, the legacy fragments as pushed.
func (r *Renderer) PolicyDrawing(ctx context.Context, node uuid.UUID) (cascadeconfig.Drawing, Explained, error) {
	facts, _, err := r.nodes.RenderFacts(ctx, node)
	if err != nil {
		return "", Explained{}, fmt.Errorf("node: %w", err)
	}
	bindings, err := r.pushed.Bindings(ctx, node)
	if err != nil {
		return "", Explained{}, fmt.Errorf("pushed bindings: %w", err)
	}
	chain, err := r.chainFor(ctx, node, facts, bindings)
	if err != nil {
		return "", Explained{}, err
	}
	legacy := false
	if chain == nil {
		fragments, err := r.legacyFragments(ctx, node)
		if err != nil {
			return "", Explained{}, err
		}
		legacy = fragments != nil && slices.ContainsFunc(bindings, func(b catalog.PushedBinding) bool { return b.Protocol == "xray" })
	}
	drawing := drawingOf(chain, legacy)
	explained, err := r.Explain(ctx, node, drawing)
	return drawing, explained, err
}
