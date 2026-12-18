package cascades

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

func TestGRESS2022RolloutScopeAndCredentials(t *testing.T) {
	from, to := uuid.New(), uuid.New()
	req := TopologyMaterialRequest{
		Mode: "chain", Positions: []input.Position{{NodeIDs: []uuid.UUID{from}, EntryProtocol: new("xray"),
			LinkProtocol: new("shadowsocks"), LinkParams: &input.LinkParams{Underlay: new("gre")}}},
		DirectionPlans: []DirectionPlan{{ID: uuid.New(), Tag: 1, Input: input.Direction{NodeIDs: []uuid.UUID{to}}}},
	}
	legs, err := planLegs(req.Positions, req.DirectionPlans)
	if err != nil || !verifiedGRESS2022(req, legs) {
		t.Fatalf("single SS2022 GRE leg rejected: %v", err)
	}
	materials, err := issueLinkMaterials(legs, nil)
	if err != nil || len(materials) != 1 {
		t.Fatalf("issue GRE link material: %v", err)
	}
	cred := linkmaterial.ParseLinkCred(materials[0].Config)
	if cred == nil {
		t.Fatal("missing GRE link credentials")
	}
	if _, _, ok := linkmaterial.GRESS2022Identities(*cred); !ok {
		t.Fatal("GRE link lacks separate AES-256 SS2022 identities")
	}
	direct := legs[0]
	direct.greMTU = 0
	materials, err = issueLinkMaterials([]legPlan{direct}, map[legKey]linkmaterial.LinkCred{direct.key: *cred})
	if err != nil || len(materials) != 1 {
		t.Fatalf("issue direct link material: %v", err)
	}
	plain := linkmaterial.ParseLinkCred(materials[0].Config)
	if plain == nil {
		t.Fatal("missing direct credentials")
	}
	if _, _, ok := linkmaterial.GRESS2022Identities(*plain); ok {
		t.Fatal("direct link received GRE-specific multi-user material")
	}
	legs[0].cell = "vless"
	if verifiedGRESS2022(req, legs) {
		t.Fatal("non-SS2022 GRE link admitted")
	}
	node := fleet.CascadeCapability{GRETunnelV1: true, ChainEngine: "singbox", Engines: []string{"singbox"}}
	if NodeCanApplyGRE(node) {
		t.Fatal("old GRE agent without explicit proof support was admitted")
	}
	// Exercise the API capability check as though the panel gate was
	// open. An otherwise compatible old peer still cannot be admitted.
	legs[0].cell = "shadowsocks"
	ready := node
	ready.GREApplyV1 = true
	ready.GRERenewalV1 = true
	node.GREApplyV1 = true
	if NodeCanApplyGRE(node) {
		t.Fatal("agent with tunnel and apply but no renewal was admitted")
	}
	facts := cascadeCapabilities{from: ready, to: node}
	var refusal *CapabilityError
	if err := facts.checkGRE(legs, true); !errors.As(err, &refusal) || refusal.Status != 409 ||
		refusal.Body["error"] != "LINK_UNDERLAY_NOT_ON_NODE" {
		t.Fatalf("old GRE receiver received API admission: %v", err)
	}
	facts[to] = ready
	if err := facts.checkGRE(legs, true); err != nil {
		t.Fatalf("explicit bilateral apply capability refused: %v", err)
	}
	node.GRERenewalV1 = true
	if !NodeCanApplyGRE(node) {
		t.Fatal("verified node capability refused")
	}
	node.Engines = nil
	if NodeCanApplyGRE(node) {
		t.Fatal("unknown installed engine was treated as GRE-capable")
	}
}
