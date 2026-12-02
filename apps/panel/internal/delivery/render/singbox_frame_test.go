package render_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestSavedSingboxDefaultMatchesBuiltin(t *testing.T) {
	const body = `{"iceslab":{"routing":"preset"},"log":{"level":"info","timestamp":true},
"inbounds":[{"type":"tun","tag":"tun-in","address":["172.18.0.1/30","fdfe:dcba:9876::1/126"],"auto_route":true,"strict_route":false,"stack":"mixed"}],
"outbounds":[{"type":"selector","tag":"Auto","outbounds":["direct"]},{"type":"direct","tag":"direct"}],
"route":{"final":"Auto","auto_detect_interface":true}}`
	frame, err := render.ParseConfigFrame("singbox", body)
	if err != nil || frame.IncludesHidden() {
		t.Fatal("built-in body should parse without hidden hosts", err)
	}
	for _, peers := range [][]render.ConfigEndpoint{nil, defaultConfigFixtureEndpoints()} {
		for _, preset := range []string{"proxy-all", "ru-split", "cn-split"} {
			opts := render.ConfigOptions{RoutingPreset: preset}
			want, err := render.BuildSingbox(peers, opts)
			if err != nil {
				t.Fatal(err)
			}
			// Even an operator body that matches the built-in Default owns its groups.
			opts.Frame, opts.Bundle = frame, "url-test"
			got, err := render.BuildSingbox(peers, opts)
			if err != nil || got != want {
				t.Fatalf("saved Default differs for %d peers, preset %s: %v", len(peers), preset, err)
			}
		}
	}
}

func TestSingboxFramePreservesCustomSlotsAndRoutes(t *testing.T) {
	const body = `{"iceslab":{"includeHiddenHosts":true,"routing":"preset"},"outbounds":[
{"type":"selector","tag":"chosen","outbounds":["own"],"default":null},
{"type":"urltest","tag":"second","outbounds":["own"]},{"type":"direct","tag":"own"}],
"route":{"custom":7,"rule_set":[{"tag":"manual"}],"final":"chosen","rules":[{"outbound":"second","extra":true}]}}`
	frame, err := render.ParseConfigFrame("singbox", body)
	if err != nil || !frame.IncludesHidden() {
		t.Fatal("frame visibility", err)
	}
	opts := render.ConfigOptions{Frame: frame, OwnPresetRules: []render.DeviceRouteRule{{Action: "proxy", Match: []string{"geoip:us"}}}}
	build := func(peers []render.ConfigEndpoint) string {
		t.Helper()
		text, err := render.BuildSingbox(peers, opts)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	peers := defaultConfigFixtureEndpoints()[:1]
	text := build(peers)
	var parsed struct {
		Outbounds []struct {
			Tag       string
			Outbounds []string
			Default   json.RawMessage
		}
		Route struct {
			Rules []struct{ Outbound string }
			Sets  []struct{ Tag string } `json:"rule_set"`
		}
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Outbounds) != 4 || len(parsed.Route.Rules) != 2 || len(parsed.Route.Sets) != 2 {
		t.Fatal("wrong group or route count")
	}
	for i := 1; i <= 2; i++ {
		members := parsed.Outbounds[i].Outbounds
		if len(members) != 2 || members[0] != parsed.Outbounds[0].Tag || members[1] != "own" {
			t.Fatal("group members")
		}
	}
	if string(parsed.Outbounds[1].Default) != "null" || len(parsed.Outbounds[2].Default) != 0 {
		t.Fatal("explicit and absent defaults")
	}
	if parsed.Route.Rules[0].Outbound != "chosen" || parsed.Route.Rules[1].Outbound != "second" || parsed.Route.Sets[0].Tag != "geoip-us" || parsed.Route.Sets[1].Tag != "manual" {
		t.Fatal("route/sets precedence")
	}
	const empty = `{
  "outbounds": [
    {
      "type": "direct",
      "tag": "own"
    }
  ],
  "route": {
    "rules": [
      {
        "outbound": "direct",
        "extra": true
      }
    ],
    "rule_set": [
      {
        "tag": "manual"
      }
    ],
    "custom": 7,
    "final": "direct"
  }
}
`
	if build(nil) != empty {
		t.Fatal("empty subscription must remove groups and rewrite references")
	}
	if build(peers) != text {
		t.Fatal("render mutated the reusable template")
	}
}

func TestSingboxFrameJSONWireOrderAndNumbers(t *testing.T) {
	const body = `{"4294967295":1e400,"10":-0,"02":9007199254740993,"2":"\udfff","__proto__":"<>&","unicode":"\u2028","literal":"\\u2028","route":{"rule_set":[1],"rules":[]},"\ud800":"\udc00","\ud801":"replacement:\ufffd"}`
	frame, err := render.ParseConfigFrame("singbox", body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := render.BuildSingbox(nil, render.ConfigOptions{Frame: frame})
	want := "{\n" + `  "2": "\udfff",
  "10": 0,
  "4294967295": null,
  "02": 9007199254740992,
  "__proto__": "<>&",
  "unicode": "` + "\u2028" + `",
  "literal": "\\u2028",
  "route": {},
  "\ud800": "\udc00",
  "\ud801": "replacement:�",
  "outbounds": []
}
`
	if err != nil || got != want {
		t.Fatalf("wire form of custom JS object differs: %v", err)
	}
}

func TestSingboxFrameShapeAndLimits(t *testing.T) {
	for _, body := range []string{
		"[]", "", "{}{}", "{", `{"nested":{"x":true,"\u0078":false}}`, `{"iceslab":null}`,
		`{"iceslab":{"routing":"ru-split"}}`, `{"iceslab":{"includeHiddenHosts":"true"}}`,
		`{"iceslab":{"unknown-private-name":false}}`,
		`{"x":` + strings.Repeat("[", 130) + "0" + strings.Repeat("]", 130) + "}",
		`{"x":"` + strings.Repeat("😀", 131072) + `"}`,
	} {
		if f, err := render.ParseConfigFrame("singbox", body); err == nil || f != nil {
			t.Fatal("invalid frame accepted")
		}
	}
	if ((*render.ConfigFrame)(nil)).IncludesHidden() {
		t.Fatal("builtin visibility")
	}
	frame, err := render.ParseConfigFrame("singbox", `{"unused":true,"outbounds":[false],"route":null}`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := render.BuildSingbox(nil, render.ConfigOptions{Frame: frame, RoutingPreset: "ru-split"})
	if err != nil || got != "{\n  \"unused\": true,\n  \"outbounds\": [\n    {}\n  ],\n  \"route\": {}\n}\n" {
		t.Fatal("custom routing without preset", err)
	}
}
