package xray

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestEntryChainRetainsProfile(t *testing.T) {
	const a = "11111111-1111-4111-8111-111111111111"
	const b = "22222222-2222-4222-8222-222222222222"
	const base = "cascade-link-out-chain-d1"
	const special = "cascade-link-out-chain-d2"
	policy := cascadeRule(special)
	policy.Action.Users = []string{a, b}
	raw := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	door := func(tag, exit string, users ...string) json.RawMessage {
		fields := map[string]any{"type": "field", "vlessRoute": tag, "outboundTag": exit}
		if users != nil {
			fields["user"] = users
		}
		return raw(fields)
	}
	fragment := &CascadeFragments{}
	for _, s := range []string{base, special, base + "-p23", "cascade-link-out-chain-d0-p23", special + "-p23"} {
		fragment.Outbounds = append(fragment.Outbounds, raw(map[string]string{"tag": s, "protocol": "socks"}))
	}
	source := door("5889", base+"-p23", a, b)
	target := door("5890", special+"-p23", a)
	auto := door("65512", "cascade-link-out-chain-d0-p23", a, b)
	plain := door("1", base, a, b)
	trap := door("1,5889,5890,65512", "blocked")
	fragment.RoutingRules = []json.RawMessage{plain, source, target, auto, trap}
	check := func(tag, exit string, users ...string) {
		t.Helper()
		var got []any
		for _, r := range renderedRules(t, []dto.NodePolicyRule{policy}, fragment) {
			if r["vlessRoute"] == tag && reflect.DeepEqual(r["domain"], []any{"youtube.com"}) {
				got = append(got, r["outboundTag"], r["user"])
			}
		}
		want := []any{exit, []any{users[0]}}
		if len(users) == 2 {
			want = append(want, "blocked", []any{users[1]})
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("route %s lost profile or target authorization: %v", tag, got)
		}
	}
	check("5889", special+"-p23", a, b)
	check("5890", special+"-p23", a)
	check("65512", special+"-p23", a, b)
	// Open source, restricted destination. A node rule must not become
	// a shortcut around the exact target profile.
	fragment.RoutingRules = []json.RawMessage{door("5889", base+"-p23"), target, door("5890", "blocked")}
	check("5889", special+"-p23", a, b)
	fragment.RoutingRules = []json.RawMessage{door("5889", base+"-p23", a), door("5889,5890", "blocked")}
	check("5889", "blocked", a)
	// With no user gate (legacy full push), preserve the profile as well.
	fragment.RoutingRules = []json.RawMessage{door("5889", base+"-p23"), door("5890", special+"-p23")}
	policy.Action.Users = []string{a}
	check("5889", special+"-p23", a)
	fragment.Outbounds = fragment.Outbounds[:len(fragment.Outbounds)-1]
	if _, err := renderMultiConfig([]InboundConfig{validInbound()}, policyUsers(), fragment, 8080, []dto.NodePolicyRule{policy}, nil); err == nil {
		t.Error("accepted a profile door without its outbound")
	}
}

func TestEntryChainIPDenialLimitsShortcuts(t *testing.T) {
	const a = "11111111-1111-4111-8111-111111111111"
	const source = "cascade-link-out-chain-d1-p23"
	f := &CascadeFragments{
		Outbounds: []json.RawMessage{json.RawMessage(`{"tag":"` + source + `","protocol":"socks"}`)},
		RoutingRules: []json.RawMessage{
			json.RawMessage(`{"type":"field","vlessRoute":"5889,5890","user":["` + a + `"],"ip":["192.0.2.0/24"],"outboundTag":"blocked"}`),
			json.RawMessage(`{"type":"field","vlessRoute":"5889","user":["` + a + `"],"outboundTag":"` + source + `"}`),
			json.RawMessage(`{"type":"field","vlessRoute":"5889,5890","outboundTag":"blocked"}`),
		},
	}
	for _, action := range []string{"direct", "warp"} {
		p := []dto.NodePolicyRule{{Match: dto.NodePolicyMatch{Port: "8088"}, Action: dto.NodePolicyAction{Kind: action}}}
		var got []map[string]any
		for _, r := range renderedRules(t, p, f) {
			if r["vlessRoute"] == "5889" && r["port"] == "8088" {
				got = append(got, r)
			}
		}
		if len(got) != 2 || got[0]["outboundTag"] != action || !reflect.DeepEqual(got[0]["ip"], []any{"0.0.0.0/0", "::/0"}) || got[1]["outboundTag"] != "blocked" || got[1]["ip"] != nil || !reflect.DeepEqual(got[1]["user"], []any{a}) {
			t.Fatalf("unsafe %s shortcut", action)
		}
	}
}
