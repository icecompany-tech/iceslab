package render

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
	wirecontract "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestStoredGREFinalPositionUsesDirectionOverride(t *testing.T) {
	topo := &topology.ChainTopology{
		Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}},
		Directions: []topology.ChainDirection{{
			LinkParams: []byte("{\"underlay\":\"direct\"}"), NodeIDs: []uuid.UUID{uuid.New()},
		}},
	}
	if hasGREUnderlay(topo) {
		t.Fatal("explicit Direct direction must override the final position")
	}
}

type greStoredTopology struct {
	chainTopology
	topology.ChainTopology
}

func (g greStoredTopology) ChainTopologyOf(context.Context, uuid.UUID) (*topology.ChainTopology, error) {
	return &g.ChainTopology, nil
}

func TestStoredGREBlocksLegacyAndChainRendering(t *testing.T) {
	for _, tcase := range []topology.ChainTopology{
		{Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}, {}}},
		{Positions: []topology.ChainPosition{{LinkParams: []byte("{\"underlay\":\"gre\"}")}},
			Directions: []topology.ChainDirection{{NodeIDs: []uuid.UUID{uuid.New()}}}},
		{Directions: []topology.ChainDirection{{LinkParams: []byte("{\"underlay\":\"gre\"}")}}},
	} {
		r := New(nil, nil).WithChain(ChainSources{Topology: greStoredTopology{ChainTopology: tcase}})
		node := uuid.New()
		got, err := r.legacyFragments(t.Context(), node)
		if got != nil || err == nil || !strings.Contains(err.Error(), "GRE") {
			t.Fatal("legacy render did not refuse GRE")
		}
		chain, err := r.chainFor(t.Context(), node, fleet.RenderFacts{}, nil)
		if chain != nil || err == nil || !strings.Contains(err.Error(), "GRE") {
			t.Fatal("chain render did not refuse GRE")
		}
	}
}

type requestGRETopology struct {
	topology.ChainTopology
}

func (g requestGRETopology) ChainTopologyOf(context.Context, uuid.UUID) (*topology.ChainTopology, error) {
	return &g.ChainTopology, nil
}
func (requestGRETopology) EnabledRulesOf(context.Context, uuid.UUID) ([]topology.PolicyRule, error) {
	return nil, nil
}
func (requestGRETopology) NodePolicyRules(context.Context, uuid.UUID) ([]topology.PolicyRule, bool, error) {
	return nil, false, nil
}
func (requestGRETopology) HopCascadeOf(context.Context, uuid.UUID) (*topology.HopCascade, error) {
	return nil, nil
}
func (requestGRETopology) LegsFrom(context.Context, uuid.UUID, uuid.UUID, int32) (int, error) {
	return 0, nil
}

type requestGRENodes struct {
	node, peer uuid.UUID
	secret     []byte
	cores      map[uuid.UUID][]byte
}

func (n requestGRENodes) LiveAddresses(context.Context, []uuid.UUID) (map[uuid.UUID]string, error) {
	return map[uuid.UUID]string{n.node: "198.51.100.2:2443", n.peer: "198.51.100.3:2443"}, nil
}
func (n requestGRENodes) Addresses(context.Context, []uuid.UUID) (map[uuid.UUID]string, error) {
	return map[uuid.UUID]string{n.node: "198.51.100.2:2443", n.peer: "198.51.100.3:2443"}, nil
}
func (n requestGRENodes) ChainSecret(context.Context, uuid.UUID) ([]byte, bool, error) {
	return n.secret, true, nil
}
func (n requestGRENodes) Live(_ context.Context, id uuid.UUID) (fleet.NodeRow, bool, error) {
	return fleet.NodeRow{ID: id, Cores: n.cores[id]}, true, nil
}

type requestGREPolicies struct {
	policies []routing.RoutePolicy
}

func (p requestGREPolicies) List(context.Context) ([]routing.RoutePolicy, error) {
	return p.policies, nil
}

type requestGREOutbounds struct{}

func (requestGREOutbounds) ByID(context.Context, []uuid.UUID) (map[uuid.UUID]routing.RawOutbound, error) {
	return map[uuid.UUID]routing.RawOutbound{}, nil
}

type requestGREGates struct{}

func (requestGREGates) EntryGate(context.Context, uuid.UUID, uuid.UUID) (subscribers.Gate, error) {
	return subscribers.Gate{Kind: subscribers.GateNone}, nil
}

type requestGREMaterial struct {
	material  wirecontract.ChainGRETunnel
	materials map[uuid.UUID]wirecontract.ChainGRETunnel
}

func (g requestGREMaterial) ActiveGREMaterial(_ context.Context, _ uuid.UUID, _ uuid.UUID, _ uuid.UUID, node uuid.UUID, _ int32, _ time.Time) (wirecontract.ChainGRETunnel, error) {
	if material, ok := g.materials[node]; ok {
		return material, nil
	}
	return g.material, nil
}

func TestRequestRendersActiveGREBeforeLegacyFragments(t *testing.T) {
	node, peer, cascade, link := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	entryProtocol := "hysteria"
	cred, err := linkmaterial.NewGRESS2022LinkCred(27003)
	if err != nil {
		t.Fatal(err)
	}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	material := wirecontract.ChainGRETunnel{LinkID: link.String(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	topo := requestGRETopology{ChainTopology: topology.ChainTopology{
		CascadeID:  cascade,
		Positions:  []topology.ChainPosition{{Position: 0, EntryProtocol: &entryProtocol, NodeIDs: []uuid.UUID{node}}},
		Directions: []topology.ChainDirection{{Tag: 1, LinkParams: []byte(`{"underlay":"gre"}`), NodeIDs: []uuid.UUID{peer}}},
		Links:      []topology.ChainLink{{FromNodeID: node, ToNodeID: peer, DirectionTag: 1, Config: rawCred}},
	}}
	f := fake{facts: fleet.RenderFacts{Address: "198.51.100.2:2443"}}
	exitMaterial := material
	exitMaterial.LocalOuter, exitMaterial.RemoteOuter = material.RemoteOuter, material.LocalOuter
	exitMaterial.LocalInnerCIDR, exitMaterial.RemoteInner = "172.23.197.2/32", "172.23.197.1"
	r := New(f, f).WithChain(ChainSources{
		Topology: topo, Policies: requestGREPolicies{}, Outbounds: requestGREOutbounds{}, Nodes: requestGRENodes{node: node, peer: peer, secret: bytes.Repeat([]byte{0x31}, 32)},
		Gates: requestGREGates{}, GRE: requestGREMaterial{materials: map[uuid.UUID]wirecontract.ChainGRETunnel{node: material, peer: exitMaterial}},
	})
	req, err := r.Request(t.Context(), node)
	if err != nil {
		t.Fatalf("active GRE request was rejected by legacy preflight: %v", err)
	}
	if req == nil || req.Chain == nil || len(req.Chain.GRETunnels) != 1 || req.Cascade != nil {
		t.Fatalf("request did not carry the active native GRE chain: %+v", req)
	}
	if !strings.Contains(string(req.Chain.Config), `"final":"out-d1"`) || strings.Contains(string(req.Chain.Config), `"tag":"direct"`) {
		t.Fatalf("GRE chain fell back to legacy/direct config: %s", req.Chain.Config)
	}
	exitReq, err := r.Request(t.Context(), peer)
	if err != nil {
		t.Fatalf("active GRE exit request was rejected: %v", err)
	}
	if exitReq == nil || exitReq.Chain == nil || len(exitReq.Chain.GRETunnels) != 1 || len(exitReq.Chain.LinkIngress) != 0 {
		t.Fatalf("GRE exit request is not NODE-compatible: %+v", exitReq)
	}
	if !strings.Contains(string(exitReq.Chain.Config), `"final":"direct"`) {
		t.Fatalf("GRE exit did not render a terminal direct route: %s", exitReq.Chain.Config)
	}
}

func TestRequestGREMultiProtocolRequiresBothNodeCapabilitiesAndSerializesNodeShape(t *testing.T) {
	node, peer, cascade, link := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	entryProtocol := "hysteria"
	cred := chainconfig.LinkCred{Protocol: "vless", Port: 27004, Underlay: "gre", UUID: "00000000-0000-4000-8000-000000000004", TLS: &chainconfig.LinkTLS{CertPem: "cert", KeyPem: "key"}}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	material := wirecontract.ChainGRETunnel{LinkID: link.String(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	exitMaterial := material
	exitMaterial.LocalOuter, exitMaterial.RemoteOuter = material.RemoteOuter, material.LocalOuter
	exitMaterial.LocalInnerCIDR, exitMaterial.RemoteInner = "172.23.197.2/32", "172.23.197.1"
	topo := requestGRETopology{ChainTopology: topology.ChainTopology{
		CascadeID:  cascade,
		Positions:  []topology.ChainPosition{{Position: 0, EntryProtocol: &entryProtocol, NodeIDs: []uuid.UUID{node}}},
		Directions: []topology.ChainDirection{{Tag: 1, LinkParams: []byte(`{"underlay":"gre"}`), NodeIDs: []uuid.UUID{peer}}},
		Links:      []topology.ChainLink{{FromNodeID: node, ToNodeID: peer, DirectionTag: 1, Config: rawCred}},
	}}
	newRenderer := func(peerCapability bool) *Renderer {
		f := fake{facts: fleet.RenderFacts{Address: "198.51.100.2:2443"}}
		return New(f, f).WithChain(ChainSources{
			Topology: topo, Policies: requestGREPolicies{}, Outbounds: requestGREOutbounds{},
			Nodes: requestGRENodes{node: node, peer: peer, secret: bytes.Repeat([]byte{0x31}, 32), cores: map[uuid.UUID][]byte{
				node: []byte(`{"greMultiProtocolV1":true}`),
				peer: []byte(fmt.Sprintf(`{"greMultiProtocolV1":%t}`, peerCapability)),
			}},
			Gates: requestGREGates{}, GRE: requestGREMaterial{materials: map[uuid.UUID]wirecontract.ChainGRETunnel{node: material, peer: exitMaterial}},
		})
	}
	if parsed := chainconfig.ParseLinkCred(rawCred); parsed == nil {
		t.Fatalf("VLESS GRE credential did not parse: %s", rawCred)
	}
	probe, err := newRenderer(false).readTopology(t.Context(), node)
	if err != nil || probe == nil || len(probe.links) != 1 || probe.links[0].cred.Protocol != "vless" || probe.links[0].underlay != "gre" {
		t.Fatalf("multi-protocol GRE fixture was not read as expected: top=%+v err=%v", probe, err)
	}
	if err := newRenderer(false).requireGREMultiProtocol(t.Context(), node, probe); err == nil {
		t.Fatal("capability gate accepted a legacy peer")
	}
	if _, err := newRenderer(false).Request(t.Context(), node); err == nil || !strings.Contains(err.Error(), "greMultiProtocolV1") {
		t.Fatalf("legacy peer was not refused: %v", err)
	}
	req, err := newRenderer(true).Request(t.Context(), node)
	if err != nil {
		t.Fatalf("both capable nodes refused: %v", err)
	}
	if req == nil || req.Chain == nil || len(req.Chain.GRETunnels) != 1 || len(req.Chain.LinkIngress) != 0 {
		t.Fatalf("request is not the one-pair native drawing: %+v", req)
	}
	var drawing struct {
		Inbounds  []map[string]any `json:"inbounds"`
		Outbounds []map[string]any `json:"outbounds"`
		Route     map[string]any   `json:"route"`
	}
	if err := json.Unmarshal(req.Chain.Config, &drawing); err != nil {
		t.Fatal(err)
	}
	if len(drawing.Outbounds) != 1 || drawing.Outbounds[0]["type"] != "vless" || drawing.Route["final"] != "out-d1" {
		t.Fatalf("VLESS drawing is not a private GRE-only shape: %+v", drawing)
	}
	tls, ok := drawing.Outbounds[0]["tls"].(map[string]any)
	if !ok || tls["enabled"] != true || tls["insecure"] != false || tls["server_name"] != "link.iceslab.local" {
		t.Fatalf("VLESS drawing lost pinned TLS: %+v", drawing.Outbounds[0])
	}
	if _, ok := drawing.Outbounds[0]["flow"]; ok || strings.Contains(string(req.Chain.Config), "reality") || strings.Contains(string(req.Chain.Config), `"tag":"direct"`) {
		t.Fatalf("VLESS GRE drawing contains forbidden fallback/REALITY/flow: %s", req.Chain.Config)
	}
}

func TestLinkIngressSkipsGREButPreservesDirectAndAWGFiltering(t *testing.T) {
	node, directFrom, greFrom, awgFrom := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cred := chainconfig.LinkCred{Protocol: "vless", Port: 24001, UUID: uuid.NewString()}
	got := (&topo{hosts: map[uuid.UUID]string{directFrom: "198.51.100.10", greFrom: "198.51.100.11", awgFrom: "198.51.100.12"}, links: []topoLink{
		{from: directFrom, to: node, underlay: "direct", cred: cred},
		{from: greFrom, to: node, underlay: "gre", cred: cred},
		{from: awgFrom, to: node, underlay: "awg", cred: cred},
	}}).linkIngress(node)
	if len(got) != 1 || got[0].Port != cred.Port || !slices.Equal(got[0].AllowFrom, []string{"198.51.100.10"}) {
		t.Fatalf("unexpected link ingress filtering: %+v", got)
	}
}

func TestGREChainFiltersUnassignedGlobalRoutePolicies(t *testing.T) {
	node, peer, cascade, link := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	entryProtocol := "hysteria"
	cred, err := linkmaterial.NewGRESS2022LinkCred(27003)
	if err != nil {
		t.Fatal(err)
	}
	rawCred, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	global := routing.RoutePolicy{ID: uuid.New(), Name: "Без рекламы", Ordinal: 1, DirectDomains: []string{"geosite:google"}, BlockDomains: []string{"geosite:category-ads-all"}}
	assigned := routing.RoutePolicy{ID: uuid.New(), Name: "assigned", Ordinal: 2, BlockDomains: []string{"geosite:ads"}}
	base := topology.ChainTopology{
		CascadeID:  cascade,
		Positions:  []topology.ChainPosition{{Position: 0, EntryProtocol: &entryProtocol, NodeIDs: []uuid.UUID{node}}},
		Directions: []topology.ChainDirection{{Tag: 1, LinkParams: []byte(`{"underlay":"gre"}`), NodeIDs: []uuid.UUID{peer}}},
		Links:      []topology.ChainLink{{FromNodeID: node, ToNodeID: peer, DirectionTag: 1, Config: rawCred}},
	}
	material := wirecontract.ChainGRETunnel{LinkID: link.String(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	f := fake{facts: fleet.RenderFacts{Address: "198.51.100.2:2443"}}
	newRenderer := func(topo topology.ChainTopology) *Renderer {
		exitMaterial := material
		exitMaterial.LocalOuter, exitMaterial.RemoteOuter = material.RemoteOuter, material.LocalOuter
		exitMaterial.LocalInnerCIDR, exitMaterial.RemoteInner = "172.23.197.2/32", "172.23.197.1"
		return New(f, f).WithChain(ChainSources{
			Topology: requestGRETopology{ChainTopology: topo}, Policies: requestGREPolicies{policies: []routing.RoutePolicy{global, assigned}},
			Outbounds: requestGREOutbounds{}, Nodes: requestGRENodes{node: node, peer: peer, secret: bytes.Repeat([]byte{0x31}, 32)},
			Gates: requestGREGates{}, GRE: requestGREMaterial{materials: map[uuid.UUID]wirecontract.ChainGRETunnel{node: material, peer: exitMaterial}},
		})
	}
	withoutEntry := newRenderer(base)
	got, err := withoutEntry.readTopology(t.Context(), node)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.policies) != 0 {
		t.Fatalf("unassigned global policies leaked into GRE topology: %+v", got)
	}

	base.EntryPolicyID = &assigned.ID
	withEntry := newRenderer(base)
	got, err = withEntry.readTopology(t.Context(), node)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.policies) != 1 || got.policies[0].Ordinal != int(assigned.Ordinal) || !slices.Equal(got.policies[0].BlockDomains, assigned.BlockDomains) {
		t.Fatalf("assigned GRE entry policy was not preserved: %+v", got)
	}
	for _, underlay := range []string{"direct", "awg"} {
		legacy := base
		legacy.Directions = []topology.ChainDirection{{Tag: 1, LinkParams: []byte(`{"underlay":"` + underlay + `"}`), NodeIDs: []uuid.UUID{peer}}}
		got, err = newRenderer(legacy).readTopology(t.Context(), node)
		if err != nil {
			t.Fatalf("%s topology read failed: %v", underlay, err)
		}
		if got == nil || len(got.policies) != 2 {
			t.Fatalf("%s topology lost global policies: %+v", underlay, got)
		}
	}
}
