package render

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type fakeTopology struct {
	rules []topology.PolicyRule
	legs  map[uuid.UUID]int // by cascade
}

func (f fakeTopology) ChainTopologyOf(context.Context, uuid.UUID) (*topology.ChainTopology, error) {
	return nil, nil
}

func (f fakeTopology) EnabledRulesOf(context.Context, uuid.UUID) ([]topology.PolicyRule, error) {
	return f.rules, nil
}

func (f fakeTopology) NodePolicyRules(context.Context, uuid.UUID) ([]topology.PolicyRule, bool, error) {
	return f.rules, true, nil
}

func (f fakeTopology) HopCascadeOf(context.Context, uuid.UUID) (*topology.HopCascade, error) {
	return nil, nil
}

func (f fakeTopology) LegsFrom(_ context.Context, cascade, _ uuid.UUID, _ int32) (int, error) {
	return f.legs[cascade], nil
}

type fakeGates map[uuid.UUID]subscribers.Gate

func (f fakeGates) EntryGate(_ context.Context, _, cascade uuid.UUID) (subscribers.Gate, error) {
	return f[cascade], nil
}

// Every reason a rule is left out, and the two ways a cascade rule is drawn: for
// everybody at an entry that cannot tell its users apart, or for the users the door
// of its direction lets through (node-policies.service.ts:387-505).
func TestExplainNamesEveryRuleLeftOutAndWhy(t *testing.T) {
	tag := func(n int32) *int32 { return &n }
	id := func(u uuid.UUID) *uuid.UUID { return &u }
	gated, ungated, unknown, pooled := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	rules := []topology.PolicyRule{
		{ID: uuid.New(), MatchDomain: []string{"geoip:ru"}, ActionKind: "block"},
		{ID: uuid.New(), MatchDomain: []string{"domain:ads.example"}, ActionKind: "block"},
		{ID: uuid.New(), ActionKind: "cascade"},
		{ID: uuid.New(), ActionKind: "cascade", DirectionTag: tag(1), DirectionCascadeID: id(pooled)},
		{ID: uuid.New(), ActionKind: "cascade", DirectionTag: tag(1), DirectionCascadeID: id(ungated)},
		{ID: uuid.New(), ActionKind: "cascade", DirectionTag: tag(2), DirectionCascadeID: id(gated)},
		{ID: uuid.New(), ActionKind: "cascade", DirectionTag: tag(3), DirectionCascadeID: id(gated)},
		{ID: uuid.New(), ActionKind: "cascade", DirectionTag: tag(1), DirectionCascadeID: id(unknown)},
	}
	gate := map[string]map[int]bool{
		"u-b": {topology.RouteTag(0, 1): true},
		"u-a": {topology.RouteTag(1, 1): true},
		"u-c": {topology.AutoRouteTag(0): true},
	}
	r := &Renderer{chain: &ChainSources{
		Topology: fakeTopology{rules: rules, legs: map[uuid.UUID]int{pooled: 2, ungated: 1, gated: 1, unknown: 1}},
		Gates: fakeGates{
			ungated: {Kind: subscribers.GateUngated},
			gated:   {Kind: subscribers.GateByPeople, AllowedTagsOf: gate},
			unknown: {Kind: subscribers.GateNone},
		},
	}}
	got, err := r.Explain(context.Background(), uuid.New(), cascadeconfig.DrawingHandover)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[uuid.UUID]NotDrawnReason{}
	for _, n := range got.NotDrawn {
		reasons[n.RuleID] = n.Reason
	}
	want := map[int]NotDrawnReason{0: LostCondition, 2: DirectionNotDialled, 3: DirectionNotDialled, 6: NobodyMayTake}
	if len(reasons) != len(want) {
		t.Fatalf("left out: %v", got.NotDrawn)
	}
	for i, reason := range want {
		if reasons[rules[i].ID] != reason {
			t.Errorf("rule %d: %q, want %q", i, reasons[rules[i].ID], reason)
		}
	}
	if len(got.Ungated) != 1 || got.Ungated[0] != rules[4].ID {
		t.Errorf("ungated: %v", got.Ungated)
	}
	blob, err := json.Marshal(got.Policy)
	if err != nil {
		t.Fatal(err)
	}
	const policy = `{"rules":[` +
		`{"match":{"domain":["domain:ads.example"]},"action":{"kind":"block"}},` +
		`{"match":{},"action":{"kind":"cascade","exit":"cascade-link-out-chain-d1"}},` +
		`{"match":{},"action":{"kind":"cascade","exit":"cascade-link-out-chain-d2","users":["u-a","u-b"]}},` +
		`{"match":{},"action":{"kind":"cascade","exit":"cascade-link-out-chain-d1"}}]}`
	if string(blob) != policy {
		t.Errorf("policy:\n%s\nwant\n%s", blob, policy)
	}
	none, err := r.Explain(context.Background(), uuid.New(), cascadeconfig.DrawingNone)
	if err != nil {
		t.Fatal(err)
	}
	drawnNone := 0
	for _, n := range none.NotDrawn {
		if n.Reason == NoCascadeDrawing {
			drawnNone++
		}
	}
	if drawnNone != 4 {
		t.Errorf("drawing none leaves out every dialled cascade rule: %d of 4", drawnNone)
	}
}
