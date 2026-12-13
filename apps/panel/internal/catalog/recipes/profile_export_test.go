package recipes

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

func TestRecipeSlugMatchesProfileExportContract(t *testing.T) {
	id := "12345678-1234-4234-8234-123456789abc"
	if got := recipeSlug(" My REALITY / Profile ", id); got != "my-reality-profile" {
		t.Fatalf("slug = %q", got)
	}
	if got := recipeSlug("!!!", id); got != "profile-12345678" {
		t.Fatalf("fallback slug = %q", got)
	}
}

func TestExportFieldAllowlist(t *testing.T) {
	cfg := map[string]any{
		"realityServerNames": []any{"first.example", 42, "second.example"},
		"obfuscation":        map[string]any{"jc": 7},
		"privateKey":         "not-exportable",
		"method":             "aes-128-gcm",
	}
	for field, want := range map[string]any{
		"xrayServerNames": "first.example, second.example",
		"xraySubprotocol": "vless",
		"awgPreset":       "custom",
		"awgJc":           7,
		"ssMethod":        "aes-128-gcm",
		"privateKey":      nil,
		"method":          nil,
	} {
		if got := exportField(field, cfg); got != want {
			t.Errorf("unexpected export for %s", field)
		}
	}
}

func TestProfileRecipeNeverExportsSecrets(t *testing.T) {
	id := uuid.New()
	p := catalog.Profile{ID: id, Name: "Reality", Protocol: "xray", Config: json.RawMessage(`{"security":"reality","realityPrivateKey":"secret","uuid":"private","network":"ws","path":"/edge"}`)}
	r, err := profileRecipe(p)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	text := string(b)
	for _, secret := range []string{"realityPrivateKey", "private", "uuid"} {
		if strings.Contains(text, secret) {
			t.Fatalf("recipe leaked %q: %s", secret, text)
		}
	}
	if r["protocol"] != "xray" || r["apply"] == nil {
		t.Fatalf("unexpected recipe: %#v", r)
	}
}

func TestProfileRecipeUsesNativeForNonSingboxAndExportsSafeFields(t *testing.T) {
	defaults := map[string]string{"hysteria": "native", "amneziawg": "native", "naive": "native", "shadowsocks": "native", "mtproto": "native", "mieru": "native", "tuic": "singbox", "anytls": "singbox", "shadowtls": "singbox"}
	for protocol, want := range defaults {
		t.Run(protocol, func(t *testing.T) {
			p := catalog.Profile{ID: uuid.New(), Name: "fixture", Protocol: protocol, Engine: nil, Config: json.RawMessage(`{"obfuscation":{"jc":7,"jmin":3,"jmax":9},"subnet":"10.0.0.0/24","domain":"example.test","method":"aes-128-gcm","mtu":1400,"serverName":"example.test","handshake":"example.test","ssMethod":"aes-128-gcm"}`)}
			r, err := profileRecipe(p)
			if err != nil {
				t.Fatal(err)
			}
			if r["engine"] != want {
				t.Fatalf("engine=%v want %s", r["engine"], want)
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), "obfuscation") {
				t.Fatal("internal config key leaked")
			}
		})
	}
	engine := "singbox"
	r, err := profileRecipe(catalog.Profile{ID: uuid.New(), Name: "override", Protocol: "xray", Engine: &engine})
	if err != nil || r["engine"] != "singbox" {
		t.Fatalf("explicit engine override: %#v %v", r, err)
	}
}
