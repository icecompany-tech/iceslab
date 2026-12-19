package profiles_test

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profiles"
)

func field(t *testing.T, protocol, config, name string) profiles.Field {
	t.Helper()
	f, ok := profiles.ResolveHostFields(protocol, json.RawMessage(config))[name]
	if !ok {
		t.Fatalf("%s %s: no field %s", protocol, config, name)
	}
	return f
}

// Self-steal serves each node's own domain: the profile cannot say what the SNI
// inherits, and says why. The copy has no self-steal profile, so this holds it.
func TestSelfStealInheritsNoSNI(t *testing.T) {
	f := field(t, "xray", `{"security":"reality","realityMode":"self-steal","realityServerNames":["a.example"]}`, "sniOverride")
	if f["supported"] != true || f["inherited"] != nil || f["reason"] == nil {
		t.Fatalf("got %v", f)
	}
}

func TestAWebSocketProfileHasAPathAndAHost(t *testing.T) {
	path := field(t, "xray", `{"network":"ws","host":"cdn.example"}`, "pathOverride")
	host := field(t, "xray", `{"network":"ws","host":"cdn.example"}`, "hostHeaderOverride")
	if path["supported"] != true || path["inherited"] != "/" || host["inherited"] != "cdn.example" {
		t.Fatalf("path %v, host %v", path, host)
	}
	if _, has := path["reason"]; has {
		t.Fatal("a supported path gives no reason")
	}
}

// Off xray the TLS fields are unsupported with a reason and no inherited key at all:
// absent and null are two answers.
func TestNaiveInheritsItsHostnameAndNoTLSField(t *testing.T) {
	addr := field(t, "naive", `{"hostname":"n.example"}`, "addressOverride")
	if addr["inherited"] != "n.example" {
		t.Fatalf("address %v", addr)
	}
	sni := field(t, "naive", `{"hostname":"n.example"}`, "sniOverride")
	if _, has := sni["inherited"]; has || sni["supported"] != false {
		t.Fatalf("sni %v", sni)
	}
}

func TestAnUnknownProtocolGetsOnlyTheUniversalFields(t *testing.T) {
	if got := len(profiles.ResolveHostFields("tuic", json.RawMessage(`{}`))); got != 8 {
		t.Fatalf("%d fields", got)
	}
}
