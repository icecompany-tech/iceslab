package render

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// Taken from Node's crypto with the old function's body, 10.11.
func TestTheMtprotoSecretIsTheOldOne(t *testing.T) {
	got := mtprotoSecret("3f4701e2-cb8a-4857-9405-cd2bcfff5752", "www.cloudflare.com")
	if want := "eea3bc555324a5da970f10ce9be3c5c0ee7777772e636c6f7564666c6172652e636f6d"; got != want {
		t.Fatalf("got %s", got)
	}
}

func TestWhichNameACMETakes(t *testing.T) {
	for addr, want := range map[string]string{
		"node.example.com:1337": "node.example.com", "203.0.113.5:1337": "", "[2001:db8::1]:1337": "",
		"localhost": "", "Node.Example.COM": "node.example.com",
	} {
		if got := acmeHostname(addr); got != want {
			t.Errorf("%s: %q", addr, got)
		}
	}
	if got := selfSignedHost("[2001:db8::1]:1337"); got != "2001:db8::1" {
		t.Errorf("self-signed host %q", got)
	}
}

type fake struct {
	bindings []catalog.PushedBinding
	facts    fleet.RenderFacts
}

func (f fake) Bindings(context.Context, uuid.UUID) ([]catalog.PushedBinding, error) {
	return f.bindings, nil
}
func (f fake) RenderFacts(context.Context, uuid.UUID) (fleet.RenderFacts, bool, error) {
	return f.facts, true, nil
}

// The old push minted the pair or the geometry here; the read-only render names
// what is missing instead.
func TestMissingMaterialIsNamed(t *testing.T) {
	three := int16(3)
	for material, f := range map[string]fake{
		"hysteria_tls":  {bindings: []catalog.PushedBinding{{ID: uuid.New(), Protocol: "hysteria"}}, facts: fleet.RenderFacts{Address: "203.0.113.5:1337"}},
		"awg3_geometry": {bindings: []catalog.PushedBinding{{ID: uuid.New(), Protocol: "amneziawg", AwgProtocol: &three}}, facts: fleet.RenderFacts{Address: "n.example.com"}},
	} {
		_, err := New(f, f).Request(context.Background(), uuid.New())
		var mm *MaterialMissing
		if !errors.As(err, &mm) || mm.Material != material {
			t.Errorf("%s: %v", material, err)
		}
	}
}

func TestXrayFlowUsesEffectiveBindingSecurity(t *testing.T) {
	for _, tc := range []struct{ profile, override, want string }{
		{"none", "", ""},
		{"tls", "none", ""},
		{"none", "tls", "xtls-rprx-vision"},
		{"reality", "", "xtls-rprx-vision"},
	} {
		b := catalog.PushedBinding{ID: uuid.New(), Protocol: "xray", Port: 443,
			Config: []byte(`{"security":"` + tc.profile + `","flow":"xtls-rprx-vision","subprotocol":"vless"}`)}
		if tc.override != "" {
			b.Overrides = []byte(`{"security":"` + tc.override + `"}`)
		}
		f := fake{bindings: []catalog.PushedBinding{b}, facts: fleet.RenderFacts{Address: "node.example.com"}}
		req, err := New(f, f).Request(context.Background(), uuid.New())
		if err != nil {
			t.Fatal(err)
		}
		var wire struct{ Flow string }
		if err := json.Unmarshal(req.Inbounds[0].Config, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Flow != tc.want {
			t.Errorf("profile %q override %q got flow %q want %q", tc.profile, tc.override, wire.Flow, tc.want)
		}
	}
}

// Overrides win over the profile's config; a disabled node is sent nothing.
func TestOverridesWinAndADisabledNodeGetsNothing(t *testing.T) {
	f := fake{bindings: []catalog.PushedBinding{{
		ID: uuid.New(), Protocol: "naive", Port: 443, ProfileName: "n <&>",
		Config: []byte(`{"a":1,"b":1}`), Overrides: []byte(`{"b":2}`),
	}}, facts: fleet.RenderFacts{Address: "n.example.com"}}
	req, err := New(f, f).Request(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]float64
	if err := json.Unmarshal(req.Inbounds[0].Config, &cfg); err != nil || cfg["a"] != 1 || cfg["b"] != 2 {
		t.Fatalf("config %s", req.Inbounds[0].Config)
	}
	f.facts.Status = "disabled"
	if req, _ := New(f, f).Request(context.Background(), uuid.New()); req != nil {
		t.Fatal("a disabled node was sent a request")
	}
}

func TestWarpIsCarriedToEveryNativeXrayInboundOnly(t *testing.T) {
	native := "xray"
	foreign := "singbox"
	f := fake{bindings: []catalog.PushedBinding{
		{ID: uuid.New(), Protocol: "xray", Engine: &native, Port: 443, Config: []byte(`{"security":"none"}`)},
		{ID: uuid.New(), Protocol: "xray", Engine: &foreign, Port: 8443, Config: []byte(`{"security":"none"}`)},
		{ID: uuid.New(), Protocol: "xray", Engine: &native, Port: 9443, Config: []byte(`{"security":"none"}`)},
	}, facts: fleet.RenderFacts{
		Address:     "node.example.com",
		WarpEnabled: true,
		WarpAccount: []byte(`{"secretKey":"secret","address":["172.16.0.2/32"],"publicKey":"pub","endpoint":"ep","reserved":[1,2,3]}`),
	}}
	req, err := New(f, f).Request(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Inbounds) != 3 {
		t.Fatalf("inbounds = %d, want 3", len(req.Inbounds))
	}
	for i, in := range req.Inbounds {
		var cfg map[string]any
		if err := json.Unmarshal(in.Config, &cfg); err != nil {
			t.Fatal(err)
		}
		_, hasWarp := cfg["warp"]
		want := i != 1
		if hasWarp != want {
			t.Errorf("inbound %d engine %q warp=%v, want %v", i, in.Engine, hasWarp, want)
		}
	}
}
