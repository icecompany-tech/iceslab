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
	if err != nil || !verifiedGREPair(req, legs) {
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

func TestGREProtocolRequiresBothAgents(t *testing.T) {
	pair := nodePair{uuid.New(), uuid.New()}
	ready := fleet.CascadeCapability{
		GRETunnelV1: true, GREApplyV1: true, GRERenewalV1: true, GREMultiProtocolV1: true,
		ChainEngine: "singbox", Engines: []string{"singbox"},
	}
	older := ready
	older.GREMultiProtocolV1 = false
	for _, protocol := range []string{"shadowsocks", "vless", "hy2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			legs := []legPlan{{key: legKey{pair: pair}, cell: protocol, greMTU: 1400}}
			if err := (cascadeCapabilities{pair.from: ready, pair.to: ready}).checkGRE(legs, true); err != nil {
				t.Fatal(err)
			}
			for _, facts := range []cascadeCapabilities{{pair.from: older, pair.to: ready}, {pair.from: ready, pair.to: older}} {
				err := facts.checkGRE(legs, true)
				if protocol == "shadowsocks" {
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				var refusal *CapabilityError
				if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Body["error"] != "GRE_PROTOCOL_NOT_ON_NODE" {
					t.Fatalf("old endpoint admitted %s: %v", protocol, err)
				}
			}
		})
	}
}

func TestGRETransportMaterialDoesNotCrossUnderlays(t *testing.T) {
	for _, protocol := range []string{"vless", "hy2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			issue := func(p legPlan, old *linkmaterial.LinkCred) *linkmaterial.LinkCred {
				t.Helper()
				var stored map[legKey]linkmaterial.LinkCred
				if old != nil {
					stored = map[legKey]linkmaterial.LinkCred{p.key: *old}
				}
				materials, err := issueLinkMaterials([]legPlan{p}, stored)
				if err != nil || len(materials) != 1 {
					t.Fatalf("issue leg material: %v", err)
				}
				c := linkmaterial.ParseLinkCred(materials[0].Config)
				if c == nil {
					t.Fatal("could not parse issued material")
				}
				return c
			}
			p := legPlan{key: legKey{pair: nodePair{uuid.New(), uuid.New()}, tag: 1}, port: 8443, cell: protocol}
			old := issue(p, nil)
			p.greMTU = 1400
			gre := issue(p, old)
			if !linkmaterial.IsGRELinkCred(*gre) || gre.TLS == nil || gre.Reality != nil ||
				(old.TLS != nil && old.TLS.CertPem == gre.TLS.CertPem) || (old.UUID != "" && old.UUID == gre.UUID) {
				t.Fatal("GRE did not issue separate pinned TLS material")
			}
			if saved := issue(p, gre); saved.TLS == nil || *saved.TLS != *gre.TLS {
				t.Fatal("GRE edit replaced a compatible TLS identity")
			}
			p.greMTU = 0
			p.awg = true
			awg := issue(p, gre)
			if linkmaterial.IsGRELinkCred(*awg) || (awg.TLS != nil && awg.TLS.CertPem == gre.TLS.CertPem) ||
				(protocol == "vless" && (awg.Reality == nil || awg.TLS != nil)) {
				t.Fatal("AWG reused GRE TLS material")
			}
		})
	}
}
