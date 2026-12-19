package render

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	panelcontract "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREInputUsesActiveMaterialForPrivateAddresses(t *testing.T) {
	from, middle, to := uuid.New(), uuid.New(), uuid.New()
	cred := chainconfig.LinkCred{Protocol: "vless", Port: 24000, UUID: uuid.NewString()}
	left := panelcontract.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.3", RemoteOuter: "198.51.100.2", LocalInnerCIDR: "172.23.192.6/32", RemoteInner: "172.23.192.5", MTU: 1400}
	right := panelcontract.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "8", Iface: "gre-l4", LocalOuter: "198.51.100.4", RemoteOuter: "198.51.100.5", LocalInnerCIDR: "172.23.192.7/32", RemoteInner: "172.23.192.8", MTU: 1400}
	topo := &topo{hosts: map[uuid.UUID]string{from: "203.0.113.10", middle: "203.0.113.11", to: "203.0.113.12"}, links: []topoLink{
		{from: from, to: middle, tag: 1, cred: cred, underlay: "gre", gre: &left},
		{from: middle, to: to, tag: 1, cred: cred, underlay: "gre", gre: &right},
	}}
	in, err := topo.inputFor(middle, "transit", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if in == nil || in.In == nil || len(in.In.Listen) != 1 || in.In.Listen[0] != "172.23.192.6" {
		t.Fatalf("GRE inbound did not bind private local address: %+v", in)
	}
	if len(in.Out) != 1 || in.Out[0].Host != "172.23.192.8" || in.Out[0].Via != "gre-l4" {
		t.Fatalf("GRE outbound did not use private peer/interface: %+v", in.Out)
	}
}

func TestGREInputFailsClosedWithoutActiveMaterial(t *testing.T) {
	from, middle, to := uuid.New(), uuid.New(), uuid.New()
	cred := chainconfig.LinkCred{Protocol: "vless", Port: 24000, UUID: uuid.NewString()}
	topo := &topo{hosts: map[uuid.UUID]string{from: "203.0.113.10", middle: "203.0.113.11", to: "203.0.113.12"}, links: []topoLink{
		{from: from, to: middle, tag: 1, cred: cred, underlay: "gre"},
		{from: middle, to: to, tag: 1, cred: cred, underlay: "gre"},
	}}
	if _, err := topo.inputFor(middle, "transit", "secret"); err == nil {
		t.Fatal("GRE was rendered without active material")
	}
}

func TestGRENodeChainCarriesEachActiveLocalMaterialOnce(t *testing.T) {
	node, peer := uuid.New(), uuid.New()
	left := panelcontract.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.192.5/32", RemoteInner: "172.23.192.6", MTU: 1400}
	topo := &topo{links: []topoLink{
		{from: node, to: peer, underlay: "gre", gre: &left},
		{from: node, to: peer, underlay: "gre", gre: &left},
	}}
	got := topo.greTunnels(node)
	if len(got) != 1 || got[0].LinkID != left.LinkID || got[0].Iface != left.Iface {
		t.Fatalf("unexpected node GRE material: %+v", got)
	}
}
