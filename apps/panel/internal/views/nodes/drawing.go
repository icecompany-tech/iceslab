package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type drawings interface {
	Of(ctx context.Context, node uuid.UUID) (provisioning.PolicyDrawing, error)
}

// PolicyDrawing is which rules of the node's policy the push leaves out here and
// why, by the drawing the panel sends, and beside it what the node's xray says it
// did with the last render it accepted (nodes.routes.ts:367-379).
type PolicyDrawing struct {
	PolicyID *uuid.UUID                  `json:"policyId"`
	Drawing  string                      `json:"drawing"`
	NotDrawn []provisioning.RuleNotDrawn `json:"notDrawn"`
	Ungated  []uuid.UUID                 `json:"ungated"`
	Agent    map[string]any              `json:"agent"`
}

// PolicyDrawing gives a live node's policy drawing; refused NOT_FOUND when there is
// no such node.
func (v *View) PolicyDrawing(ctx context.Context, id uuid.UUID) (PolicyDrawing, error) {
	if _, found, err := v.p.Nodes.Live(ctx, id); err != nil || !found {
		if err != nil {
			return PolicyDrawing{}, fmt.Errorf("node: %w", err)
		}
		return PolicyDrawing{}, &kernel.Refusal{Code: CodeNotFound}
	}
	policies, err := v.p.Topology.PoliciesOf(ctx, []uuid.UUID{id})
	if err != nil {
		return PolicyDrawing{}, fmt.Errorf("policy: %w", err)
	}
	d, err := v.p.Drawings.Of(ctx, id)
	if err != nil {
		return PolicyDrawing{}, fmt.Errorf("policy drawing: %w", err)
	}
	agent, err := v.agentReport(ctx, id)
	if err != nil {
		return PolicyDrawing{}, err
	}
	return PolicyDrawing{PolicyID: policies[id], Drawing: d.Drawing, NotDrawn: d.NotDrawn, Ungated: d.Ungated, Agent: agent}, nil
}

// agentReport is agentPolicyReportForNode (node-policies.service.ts:303-341): the
// report the poll stored, its exits put back on the rules by the names the panel
// prints; nil for an agent that has not reported.
func (v *View) agentReport(ctx context.Context, id uuid.UUID) (map[string]any, error) {
	raw, err := v.p.Nodes.PolicyDrawn(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("policy drawn: %w", err)
	}
	var stored map[string]any
	if json.Unmarshal(raw, &stored) != nil || stored == nil {
		return nil, nil
	}
	rules, err := v.p.Topology.CascadeRulesOf(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("cascade rules: %w", err)
	}
	return reportOf(stored, rules), nil
}

// reportOf puts the exits of a stored report back on the rules that name them.
func reportOf(stored map[string]any, rules []topology.CascadeRule) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"drawing", "renderedAt", "observedAt"} {
		if x, has := stored[k]; has {
			out[k] = x
		}
	}
	notDrawn := []any{}
	list, _ := stored["notDrawn"].([]any)
	for _, x := range list {
		d, _ := x.(map[string]any)
		exit, _ := d["exit"].(string)
		ids := []string{}
		for _, r := range rules {
			if r.DirectionTag != nil && slices.Contains(provisioning.PolicyExits(int(*r.DirectionTag)), exit) {
				ids = append(ids, r.ID.String())
			}
		}
		entry := map[string]any{"ruleIds": ids}
		for _, k := range []string{"exit", "direction"} {
			if y, has := d[k]; has {
				entry[k] = y
			}
		}
		notDrawn = append(notDrawn, entry)
	}
	out["notDrawn"] = notDrawn
	return out
}
