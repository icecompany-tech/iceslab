package bindings

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
)

func TestSingboxUpdateRefusalPointsAtOverrides(t *testing.T) {
	engine := "singbox"
	err := hostcreate.CheckSingboxXrayFamilyWithOverrides("xray", &engine, []byte(`{"security":"reality","network":"ws","realityServerNames":["one"]}`), map[string]any{"network": "ws"})
	refusal, ok := err.(*hostcreate.Refusal)
	if !ok {
		t.Fatalf("error=%v, type=%T", err, err)
	}
	path, ok := refusal.Body["path"].([]string)
	if !ok || len(path) != 2 || path[0] != "overrides" || path[1] != "network" {
		t.Fatalf("path=%v", refusal.Body["path"])
	}
	if _, err := json.Marshal(refusal.Body); err != nil {
		t.Fatal(err)
	}
}

func TestParseUpdateBindingPresenceAndNull(t *testing.T) {
	in, err := ParseUpdate([]byte(`{"publicHost":null,"publicPort":null,"overrides":null,"enabled":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if !in.PublicHostSet || in.PublicHost != nil || !in.PublicPortSet || in.PublicPort != nil || !in.OverridesSet || in.Overrides != nil || in.Enabled == nil || *in.Enabled {
		t.Fatalf("nullable update was not preserved: %+v", in)
	}
	if in.Port != nil {
		t.Fatalf("omitted port changed: %+v", in)
	}

	in, err = ParseUpdate([]byte(`{"publicHost":"","publicPort":8443,"overrides":{"network":"kcp"},"port":443,"enabled":true,"future":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !in.PublicHostSet || in.PublicHost != nil || in.PublicPort == nil || *in.PublicPort != 8443 || !in.OverridesSet || in.Overrides["network"] != "kcp" || in.Port == nil || *in.Port != 443 || in.Enabled == nil || !*in.Enabled {
		t.Fatalf("present update was not parsed: %+v", in)
	}
}

func TestParseUpdateBindingRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{
		`{"port":0}`, `{"port":65536}`, `{"port":"443"}`, `{"publicHost":null,"publicPort":0}`,
		`{"publicHost":"bad host"}`, `{"publicPort":"443"}`, `{"overrides":[]}`, `{"overrides":1}`,
		`{"enabled":null}`, `{"enabled":1}`, `null`, `[]`, `{`,
	} {
		if _, err := ParseUpdate([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid update %s", raw)
		}
	}
}
