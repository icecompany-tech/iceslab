package render

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type changingLinks struct {
	fakeTopology
	special int
}

func (c changingLinks) LegsFrom(_ context.Context, _, _ uuid.UUID, dir int32) (int, error) {
	if dir == 3 {
		return 2, nil
	}
	if dir == 2 {
		return c.special, nil
	}
	return 1, nil
}

// The isolated runner passes these exact bytes to the node. No subscriber
// lookup or real credentials are used in this fixture.
func TestNoAdsPanelPolicy(t *testing.T) {
	node, cascade := uuid.New(), uuid.New()
	d1, d2, d3 := int32(1), int32(2), int32(3)
	rules := []topology.PolicyRule{
		{ID: uuid.New(), MatchDomain: []string{"domain:unavailable.test"}, ActionKind: "cascade", DirectionTag: &d3, DirectionCascadeID: &cascade},
		{ID: uuid.New(), MatchDomain: []string{"domain:google.test", "domain:youtube.test"}, ActionKind: "cascade", DirectionTag: &d2, DirectionCascadeID: &cascade},
		{ID: uuid.New(), MatchDomain: []string{"domain:test"}, ActionKind: "cascade", DirectionTag: &d1, DirectionCascadeID: &cascade},
		{ID: uuid.New(), MatchDomain: []string{"domain:direct.invalid"}, ActionKind: "direct"},
	}
	gate := subscribers.Gate{Kind: subscribers.GateByPeople, AllowedTagsOf: map[string]map[int]bool{
		"11111111-1111-4111-8111-111111111111": {topology.RouteTag(0, 0): true, topology.RouteTag(0, 1): true, topology.RouteTag(0, 2): true},
		"22222222-2222-4222-8222-222222222222": {topology.RouteTag(0, 0): true},
	}}
	r := &Renderer{chain: &ChainSources{Topology: changingLinks{fakeTopology{rules: rules}, 1}, Gates: fakeGates{cascade: gate}}}
	got, err := r.Explain(context.Background(), node, cascadeconfig.DrawingHandover)
	if err != nil || got.Policy == nil || len(got.Policy.Rules) != 4 || len(got.NotDrawn) != 1 || got.NotDrawn[0] != (RuleNotDrawn{rules[0].ID, DirectionNotDialled}) {
		t.Fatal("incomplete panel policy")
	}
	blob, err := json.Marshal(got.Policy)
	if err != nil {
		t.Fatal("encode panel policy")
	}
	delete(gate.AllowedTagsOf["11111111-1111-4111-8111-111111111111"], topology.RouteTag(0, 0))
	reduced, err := r.Explain(context.Background(), node, cascadeconfig.DrawingHandover)
	if err != nil || reduced.Policy == nil || len(reduced.Policy.Rules) != 4 || len(reduced.Policy.Rules[2].Action.Users) != 1 || reduced.Policy.Rules[2].Action.Users[0] != "22222222-2222-4222-8222-222222222222" {
		t.Fatal("reduced direction grant")
	}
	after, err := json.Marshal(reduced.Policy)
	if err != nil {
		t.Fatal("encode reduced policy")
	}
	if os.Getenv("ICESLAB_NO_ADS_LAB") == "1" {
		fmt.Printf("REDUCED_POLICY %s\n", after)
		fmt.Printf("SYNTHETIC_POLICY %s\n", blob)
	}
}

func TestUndialledDirectionPreservesOnlyItsEntryUsers(t *testing.T) {
	const a = "11111111-1111-4111-8111-111111111111"
	const b = "22222222-2222-4222-8222-222222222222"
	node, cascade := uuid.New(), uuid.New()
	d1, d2 := int32(1), int32(2)
	rules := []topology.PolicyRule{
		{ID: uuid.New(), MatchDomain: []string{"domain:google.test"}, ActionKind: "cascade", DirectionTag: &d2, DirectionCascadeID: &cascade},
		{ID: uuid.New(), MatchDomain: []string{"domain:test"}, ActionKind: "cascade", DirectionTag: &d1, DirectionCascadeID: &cascade},
	}
	gate := subscribers.Gate{Kind: subscribers.GateByPeople, AllowedTagsOf: map[string]map[int]bool{
		a: {topology.RouteTag(0, 0): true, topology.RouteTag(1, 1): true},
		b: {topology.RouteTag(0, 0): true},
	}}
	for _, n := range []int{1, 2, 0, 1} {
		r := &Renderer{chain: &ChainSources{Topology: changingLinks{fakeTopology{rules: rules}, n}, Gates: fakeGates{cascade: gate}}}
		got, err := r.Explain(context.Background(), node, cascadeconfig.DrawingHandover)
		if err != nil || got.Policy == nil {
			t.Fatal("explain failed")
		}
		blob, err := json.Marshal(got.Policy)
		if err != nil {
			t.Fatal(err)
		}
		action := `{"kind":"block-users","users":["` + a + `"]}`
		if n == 1 {
			action = `{"kind":"cascade","exit":"cascade-link-out-chain-d2","users":["` + a + `"]}`
			if len(got.NotDrawn) != 0 {
				t.Fatal("working link marked missing")
			}
		} else if len(got.NotDrawn) != 1 || got.NotDrawn[0] != (RuleNotDrawn{rules[0].ID, DirectionNotDialled}) {
			t.Fatal("missing reason")
		}
		want := `{"rules":[{"match":{"domain":["domain:google.test"]},"action":` + action + `},{"match":{"domain":["domain:test"]},"action":{"kind":"cascade","exit":"cascade-link-out-chain-d1","users":["` + a + `","` + b + `"]}}]}`
		if string(blob) != want {
			t.Fatalf("links=%d: scoped denial or ordered base route lost", n)
		}
		none, err := r.Explain(context.Background(), node, cascadeconfig.DrawingNone)
		if err != nil || len(none.NotDrawn) != 2 || len(none.Policy.Rules) != 2 || none.Policy.Rules[0].Action.Kind != "block-users" || none.Policy.Rules[1].Action.Kind != "block-users" {
			t.Fatal("drawing loss removed scoped denials")
		}
	}
}
