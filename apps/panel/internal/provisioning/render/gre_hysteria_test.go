package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
	wirecontract "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestEntrySOCKSComposition checks two independently generated parts of the same request.
// Fixtures are local to the render test package. No panel, node or external service is started.
func TestEntrySOCKSComposition(t *testing.T) {
	for _, leg := range []string{"shadowsocks", "vless", "hy2", "tuic"} {
		for _, tag := range []int32{1, 7} {
			for _, tunnel := range []string{"direct", "gre"} {
				t.Run(fmt.Sprintf("%s/tag%d/%s", leg, tag, tunnel), func(t *testing.T) { checkSOCKSComposition(t, leg, tag, tunnel) })
			}
		}
	}
}

func checkSOCKSComposition(t *testing.T, leg string, tag int32, tunnel string) {
	node, peer, cascade, link := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	entryProtocol := "hysteria"
	var cred linkmaterial.LinkCred
	var err error
	if tunnel == "gre" {
		cred, err = linkmaterial.NewGRELinkCred(leg, 27003, "")
	} else {
		cred, err = linkmaterial.NewLinkCred(leg, 27003, "", nil)
	}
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
		Directions: []topology.ChainDirection{{Tag: tag, LinkParams: []byte(fmt.Sprintf(`{"underlay":"%s"}`, tunnel)), NodeIDs: []uuid.UUID{peer}}},
		Links:      []topology.ChainLink{{FromNodeID: node, ToNodeID: peer, DirectionTag: tag, Config: rawCred}},
	}}
	f := fake{facts: fleet.RenderFacts{Address: "198.51.100.2:2443"}}
	exitMaterial := material
	exitMaterial.LocalOuter, exitMaterial.RemoteOuter = material.RemoteOuter, material.LocalOuter
	exitMaterial.LocalInnerCIDR, exitMaterial.RemoteInner = "172.23.197.2/32", "172.23.197.1"
	r := New(f, f).WithChain(ChainSources{
		Topology: topo, Policies: requestGREPolicies{}, Outbounds: requestGREOutbounds{}, Nodes: requestGRENodes{node: node, peer: peer, secret: bytes.Repeat([]byte{0x31}, 32), cores: map[uuid.UUID][]byte{node: []byte(`{"greMultiProtocolV1":true}`), peer: []byte(`{"greMultiProtocolV1":true}`)}},
		Gates: requestGREGates{}, GRE: requestGREMaterial{materials: map[uuid.UUID]wirecontract.ChainGRETunnel{node: material, peer: exitMaterial}},
	})
	req, err := r.Request(t.Context(), node)
	if err != nil {
		t.Fatalf("cannot construct request (%T)", err)
	}

	if req == nil || req.Chain == nil || req.Chain.UserCore == nil || req.Chain.UserCore.Socks == nil || req.Chain.UserCore.Engine != "hysteria" {
		t.Fatal("missing Hysteria handoff")
	}
	if (len(req.Chain.GRETunnels) > 0) != (tunnel == "gre") {
		t.Fatal("unexpected underlay")
	}
	var cfg struct {
		Route    struct{ Final string }
		Inbounds []struct {
			Type  string
			Host  string `json:"listen"`
			Port  int    `json:"listen_port"`
			Users []struct{ Username, Password string }
		}
	}
	if err := json.Unmarshal(req.Chain.Config, &cfg); err != nil {
		t.Fatal("config parse")
	}
	want := req.Chain.UserCore.Socks
	wantTag := 0
	if tunnel == "gre" {
		wantTag = int(tag)
		if len(req.Chain.Socks) != 1 || len(cfg.Inbounds) != 1 || cfg.Route.Final != fmt.Sprintf("out-d%d", tag) {
			t.Fatal("GRE must bind exactly one direction with no automatic route")
		}
	}
	listener := wirecontract.ChainSocks{Tag: wantTag, Port: 26000 + wantTag}
	if !slices.Contains(req.Chain.Socks, listener) || want.Port != listener.Port {
		t.Errorf("wrong handoff: target=%d expected=%d", want.Port, listener.Port)
	}
	var ports []int
	listeners, matches := 0, 0
	for _, in := range cfg.Inbounds {
		if in.Type != "socks" || in.Host != "127.0.0.1" {
			continue
		}
		ports = append(ports, in.Port)
		if want.Port != in.Port {
			continue
		}
		listeners++
		for _, u := range in.Users {
			if u.Username == want.Username && u.Password == want.Password && u.Username != "" && u.Password != "" {
				matches++
			}
		}
	}
	t.Logf("link=%s tag=%d underlay=%s target=%d listeners=%v matches=%d", leg, tag, tunnel, want.Port, ports, matches)
	if listeners != 1 || matches != 1 {
		t.Error("expected one matching loopback SOCKS listener and user")
	}
}
