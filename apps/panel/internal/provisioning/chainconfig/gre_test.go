package chainconfig

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func syntheticGRETLS() *LinkTLS {
	return &LinkTLS{CertPem: "-----BEGIN CERTIFICATE-----\nsynthetic\n-----END CERTIFICATE-----", KeyPem: "-----BEGIN PRIVATE KEY-----\nsynthetic\n-----END PRIVATE KEY-----"}
}

func syntheticGREServerUser() string {
	server := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	user := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	return server + ":" + user
}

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

func TestRenderGRETwoEndSS2022FixtureIsNarrowAndFailClosed(t *testing.T) {
	cred := LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-256-gcm", Psk: syntheticGREServerUser()}
	entry, err := Render(Input{
		Role: roleEntry, GRE: true, SocksPassword: "synthetic-socks", DirectionTags: []int{1},
		Out: []LegOut{{Tag: 1, Host: "172.23.197.2", Cred: cred, Via: "gre-l3", Source: "172.23.197.1"}},
	})
	if err != nil {
		t.Fatalf("entry render: %v", err)
	}
	entryOut := entry["outbounds"].([]any)
	if len(entryOut) != 1 {
		t.Fatalf("entry outbounds=%d, want only GRE peer without direct fallback", len(entryOut))
	}
	out := entryOut[0].(Obj)
	for key, want := range map[string]any{
		"type": "shadowsocks", "server": "172.23.197.2", "method": cred.Method,
		"bind_interface": "gre-l3", "inet4_bind_address": "172.23.197.1",
	} {
		if out[key] != want {
			t.Fatalf("entry outbound %s=%v, want %v", key, out[key], want)
		}
	}
	entryRoute := entry["route"].(Obj)
	if entryRoute["final"] != "out-d1" {
		t.Fatalf("entry final=%v, want out-d1", entryRoute["final"])
	}
	if _, ok := entryRoute["rules"]; ok {
		t.Fatal("entry GRE drawing must not contain route rules")
	}

	exit, err := Render(Input{
		Role: roleExit, GRE: true,
		In: &LegIn{GRE: true, Cred: cred, Listen: []string{"172.23.197.2"}, Clients: []LegClient{{Tag: 1}}},
	})
	if err != nil {
		t.Fatalf("exit render: %v", err)
	}
	exitIn := exit["inbounds"].([]any)[0].(Obj)
	if exitIn["type"] != "shadowsocks" || exitIn["listen"] != "172.23.197.2" || exitIn["listen"] == "0.0.0.0" || exitIn["method"] != cred.Method {
		t.Fatalf("exit inbound is not private SS2022: %+v", exitIn)
	}
	serverKey, userKey, ok := strings.Cut(cred.Psk, ":")
	if !ok || exitIn["password"] != serverKey {
		t.Fatalf("exit inbound did not keep only server key: %v", exitIn["password"])
	}
	users := exitIn["users"].([]any)
	if len(users) != 1 || users[0].(Obj)["password"] != userKey {
		t.Fatalf("exit inbound did not keep only user key: %+v", users)
	}
	exitOut := exit["outbounds"].([]any)
	if len(exitOut) != 1 || exitOut[0].(Obj)["type"] != "direct" {
		t.Fatalf("exit outbounds=%+v, want direct only", exitOut)
	}
	if exit["route"].(Obj)["final"] != "direct" {
		t.Fatalf("exit final=%v, want direct", exit["route"].(Obj)["final"])
	}
}

func TestRenderGRERejectsLegacyOrWildcardShape(t *testing.T) {
	for name, in := range map[string]Input{
		"legacy cipher":    {Role: roleEntry, GRE: true, Out: []LegOut{{Tag: 1, Host: "172.23.197.2", Via: "gre-l3", Source: "172.23.197.1", Cred: LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-128-gcm", Psk: "key"}}}},
		"missing source":   {Role: roleEntry, GRE: true, Out: []LegOut{{Tag: 1, Host: "172.23.197.2", Via: "gre-l3", Cred: LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-256-gcm", Psk: "key"}}}},
		"wildcard inbound": {Role: roleExit, GRE: true, In: &LegIn{GRE: true, Listen: []string{"0.0.0.0"}, Cred: LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-256-gcm", Psk: "key"}}},
		"entry policy":     {Role: roleEntry, GRE: true, Policies: []Policy{{Ordinal: 1, Direct: map[string]any{"domain": []string{"example.test"}}}}, Out: []LegOut{{Tag: 1, Host: "172.23.197.2", Via: "gre-l3", Source: "172.23.197.1", Cred: LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-256-gcm", Psk: syntheticGREServerUser()}}}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Render(in); err == nil {
				t.Fatal("invalid GRE shape was accepted")
			}
		})
	}
}

func TestRenderGREMultiProtocolTerminalShapes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cred     LinkCred
		wantType string
	}{
		{name: "vless tls", wantType: "vless", cred: LinkCred{Protocol: "vless", Port: 27004, Underlay: "gre", UUID: "00000000-0000-4000-8000-000000000004", TLS: syntheticGRETLS()}},
		{name: "hysteria2 tls", wantType: "hysteria2", cred: LinkCred{Protocol: "hy2", Port: 27005, AuthPassword: "auth", ObfsPassword: "obfs", TLS: syntheticGRETLS()}},
		{name: "tuic tls", wantType: "tuic", cred: LinkCred{Protocol: "tuic", Port: 27006, UUID: "00000000-0000-4000-8000-000000000006", Password: "password", Congestion: "bbr", TLS: syntheticGRETLS()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, err := Render(Input{Role: roleEntry, GRE: true, SocksPassword: "synthetic", DirectionTags: []int{1}, Out: []LegOut{{Tag: 1, Host: "172.23.197.2", Via: "gre-l3", Source: "172.23.197.1", Cred: tc.cred}}})
			if err != nil {
				t.Fatalf("entry render: %v", err)
			}
			if len(entry["outbounds"].([]any)) != 1 || entry["outbounds"].([]any)[0].(Obj)["type"] != tc.wantType {
				t.Fatalf("entry did not render only the GRE %s outbound: %+v", tc.wantType, entry["outbounds"])
			}
			out := entry["outbounds"].([]any)[0].(Obj)
			if out["bind_interface"] != "gre-l3" || out["inet4_bind_address"] != "172.23.197.1" || out["tls"] == nil {
				t.Fatalf("entry lost private GRE binding or TLS pin: %+v", out)
			}
			if _, ok := out["flow"]; ok || out["reality"] != nil {
				t.Fatalf("entry emitted forbidden flow/REALITY: %+v", out)
			}

			exit, err := Render(Input{Role: roleExit, GRE: true, In: &LegIn{GRE: true, Cred: tc.cred, Listen: []string{"172.23.197.2"}, Clients: []LegClient{{Tag: 1, UUID: &tc.cred.UUID}}}})
			if err != nil {
				t.Fatalf("terminal render: %v", err)
			}
			in := exit["inbounds"].([]any)[0].(Obj)
			if in["type"] != tc.wantType || in["listen"] != "172.23.197.2" || in["listen"] == "0.0.0.0" {
				t.Fatalf("terminal inbound is not private %s: %+v", tc.wantType, in)
			}
			users := in["users"].([]any)
			if len(users) != 1 || users[0].(Obj)["name"] != "lnk-d1" {
				t.Fatalf("terminal inbound lost named user: %+v", users)
			}
			if exit["route"].(Obj)["final"] != "direct" || len(exit["outbounds"].([]any)) != 1 {
				t.Fatalf("terminal drawing has fallback/extra egress: %+v", exit)
			}
		})
	}
}

func TestParseLinkCredRecoversVLESSPinnedTLS(t *testing.T) {
	raw, err := json.Marshal(LinkCred{Protocol: "vless", Port: 27004, Underlay: "gre", UUID: "00000000-0000-4000-8000-000000000004", TLS: syntheticGRETLS()})
	if err != nil {
		t.Fatal(err)
	}
	cred := ParseLinkCred(raw)
	if cred == nil || cred.TLS == nil || cred.UUID == "" || cred.Reality != nil {
		t.Fatalf("VLESS cred.UUID + cred.TLS did not roundtrip: %+v", cred)
	}
}
