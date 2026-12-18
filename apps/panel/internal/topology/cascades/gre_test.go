package cascades

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestGRELegPlanAndBothAgentChecks(t *testing.T) {
	from := uuid.New()
	transit := uuid.New()
	to := uuid.New()
	positions := []input.Position{
		{NodeIDs: []uuid.UUID{from}, Position: 0, EntryProtocol: new("xray"), LinkProtocol: new("vless"),
			LinkParams: &input.LinkParams{Underlay: new("gre")}},
		{NodeIDs: []uuid.UUID{transit}, Position: 1, LinkProtocol: new("vless"),
			LinkParams: &input.LinkParams{Underlay: new("awg")}},
	}
	directions := []DirectionPlan{{Tag: 1, ID: uuid.New(), Input: input.Direction{NodeIDs: []uuid.UUID{to}}}}
	legs, err := planLegs(positions, directions)
	if err != nil {
		t.Fatal(err)
	}
	if len(legs) != 2 || legs[0].awg || legs[0].greMTU != input.DefaultGREMTU || !legs[1].awg || legs[1].greMTU != 0 {
		t.Fatal("GRE and AWG plans were mixed")
	}
	for _, tc := range []struct {
		name  string
		facts cascadeCapabilities
		code  string
	}{
		{"unknown", nil, "LINK_UNDERLAY_NOT_ON_NODE"},
		{"source only", cascadeCapabilities{from: {GRETunnelV1: true}}, "LINK_UNDERLAY_NOT_ON_NODE"},
		{"target only", cascadeCapabilities{transit: {GRETunnelV1: true}}, "LINK_UNDERLAY_NOT_ON_NODE"},
		{"both ready", cascadeCapabilities{from: {GRETunnelV1: true}, transit: {GRETunnelV1: true}}, "GRE_MATERIAL_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused *CapabilityError
			if err := tc.facts.checkUnderlay(legs); !errors.As(err, &refused) || refused.Status != 409 ||
				refused.Body["error"] != tc.code || refused.Body["fromNodeId"] != from || refused.Body["toNodeId"] != transit {
				t.Fatalf("wrong refusal: %v", err)
			}
		})
	}
	facts := cascadeCapabilities{to: fleet.CascadeCapability{AWGMissing: true}}
	if err := facts.checkUnderlay(legs[1:]); err == nil {
		t.Fatal("AWG capability gate was bypassed")
	}
}

func TestGREMaterialPlanGroupsPhysicalPairs(t *testing.T) {
	pair := nodePair{uuid.New(), uuid.New()}
	legs := []legPlan{
		{key: legKey{pair: pair, tag: 1}, greMTU: 1400},
		{key: legKey{pair: pair, tag: 2}, greMTU: 1400},
		{key: legKey{pair: nodePair{pair.to, uuid.New()}, tag: 2}, awg: true},
	}
	peers, err := planGREPairs(legs)
	if err != nil || len(peers) != 1 || peers[0] != (grePairPlan{pair: pair, mtu: 1400}) {
		t.Fatalf("unexpected GRE pairs: %v, %v", peers, err)
	}
	legs[1].greMTU = 1410
	if _, err := planGREPairs(legs); !errors.Is(err, ErrInvalidWrite) {
		t.Fatalf("conflicting MTU accepted: %v", err)
	}
}

func TestGRELinkParamsStorageRoundTrip(t *testing.T) {
	body, err := marshalLegParams(&input.LinkParams{Underlay: new("gre"), GREMTU: new(1410)})
	if err != nil {
		t.Fatal(err)
	}
	params := legParams(body)
	if params == nil || params.Underlay == nil || *params.Underlay != "gre" || params.GREMTU == nil || *params.GREMTU != 1410 {
		t.Fatal("GRE options were lost from stored link parameters")
	}
	payload, err := json.Marshal(params)
	if err != nil || string(payload) != `{"underlay":"gre"}` {
		t.Fatalf("default response changed the closed linkParams shape: %s, %v", payload, err)
	}
}
