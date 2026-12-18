package chainconfig

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestValidateGREMaterialRequiresOwnedPrivateIPv4Material(t *testing.T) {
	from, to := uuid.New(), uuid.New()
	valid := wire.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "7", Iface: "gre-l3",
		LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.192.5/32",
		RemoteInner: "172.23.192.6", MTU: 1400}
	for name, change := range map[string]func(*wire.ChainGRETunnel){
		"bad link id":       func(m *wire.ChainGRETunnel) { m.LinkID = "link" },
		"bad revision":      func(m *wire.ChainGRETunnel) { m.Revision = "07" },
		"foreign interface": func(m *wire.ChainGRETunnel) { m.Iface = "eth0" },
		"public inner":      func(m *wire.ChainGRETunnel) { m.RemoteInner = "198.51.100.9" },
		"inner subnet":      func(m *wire.ChainGRETunnel) { m.LocalInnerCIDR = "172.23.192.5/31" },
		"bad mtu":           func(m *wire.ChainGRETunnel) { m.MTU = 1477 },
	} {
		t.Run(name, func(t *testing.T) {
			got := valid
			change(&got)
			if err := ValidateGREMaterial(got, from, to); err == nil {
				t.Fatal("invalid GRE material was accepted")
			}
		})
	}
	if err := ValidateGREMaterial(valid, from, to); err != nil {
		t.Fatalf("valid GRE material refused: %v", err)
	}
	local, err := GREInnerAddress(valid, true)
	if err != nil || local != "172.23.192.5" {
		t.Fatalf("local inner=%q err=%v", local, err)
	}
	peer, err := GREInnerAddress(valid, false)
	if err != nil || peer != "172.23.192.6" {
		t.Fatalf("peer inner=%q err=%v", peer, err)
	}
	if strings.Contains(local+peer, "198.51.100") {
		t.Fatal("public outer address leaked into GRE chain addresses")
	}
}

func TestRenderUsesGREInterfaceAndInnerAddresses(t *testing.T) {
	cred := LinkCred{Protocol: "vless", Port: 24000, UUID: uuid.NewString()}
	in, err := Render(Input{Role: roleTransit, SocksPassword: "secret", In: &LegIn{Cred: cred, Listen: []string{"172.23.192.5"}}, Out: []LegOut{{Tag: 1, Host: "172.23.192.6", Via: "gre-l3", Cred: cred}}})
	if err != nil {
		t.Fatal(err)
	}
	outs := in["outbounds"].([]any)
	out := outs[0].(Obj)
	if out["server"] != "172.23.192.6" || out["bind_interface"] != "gre-l3" {
		t.Fatalf("GRE outbound used wrong target/binding: %+v", out)
	}
	inbounds := in["inbounds"].([]any)
	if got := inbounds[0].(Obj)["listen"]; got != "172.23.192.5" {
		t.Fatalf("GRE inbound used wrong listen address: %v", got)
	}
}
