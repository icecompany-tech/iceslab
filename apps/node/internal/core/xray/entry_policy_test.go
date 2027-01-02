package xray

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestEntryPolicyRespectClosedTags(t *testing.T) {
	const a = "11111111-1111-4111-8111-111111111111"
	const b = "22222222-2222-4222-8222-222222222222"
	raw := func(rule string) json.RawMessage { return json.RawMessage(rule) }
	open := raw(`{"type":"field","vlessRoute":"9","outboundTag":"open"}`)
	one := raw(`{"type":"field","vlessRoute":"1,257","user":["` + b + `"],"outboundTag":"one"}`)
	auto := raw(`{"type":"field","vlessRoute":"65535","user":["` + a + `","` + b + `"],"network":"tcp,udp","balancerTag":"auto"}`)
	trap := raw(`{"type":"field","vlessRoute":"1,2,257,65535","outboundTag":"blocked"}`)
	doors := []json.RawMessage{open, one, auto, trap}
	policy, err := buildPolicyRules([]dto.NodePolicyRule{
		{Match: dto.NodePolicyMatch{Domain: []string{"domain:google.test"}}, Action: dto.NodePolicyAction{Kind: "cascade", Users: []string{a}, Exit: "special"}},
		{Match: dto.NodePolicyMatch{Port: "443", Network: "tcp"}, Action: dto.NodePolicyAction{Kind: "direct"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal([]any{doors, policy})
	got, tail, err := gateEntryPolicy(policy, nil, doors, nil)
	if err != nil || len(got) != 8 || !reflect.DeepEqual(tail, []json.RawMessage{open}) {
		t.Fatal("unexpected policy split")
	}
	want := []any{
		map[string]any{"type": "field", "vlessRoute": "1,257", "user": []string{b}, "network": "tcp", "port": "443", "outboundTag": "direct"}, one,
		map[string]any{"type": "field", "vlessRoute": "65535", "user": []string{a}, "domain": []string{"domain:google.test"}, "outboundTag": "special"},
		map[string]any{"type": "field", "vlessRoute": "65535", "user": []string{a, b}, "network": "tcp", "port": "443", "outboundTag": "direct"}, auto, trap, policy[0], policy[1],
	}
	encode := func(rules []any) string {
		v, e := json.Marshal(rules)
		if e != nil {
			t.Fatal(e)
		}
		return string(v)
	}
	if encode(got) != encode(want) {
		t.Fatal("intersection, precedence or trap lost")
	}
	again, _, err := gateEntryPolicy(policy, nil, doors, nil)
	after, _ := json.Marshal([]any{doors, policy})
	if err != nil || encode(again) != encode(got) || string(before) != string(after) {
		t.Fatal("policy mutated or unstable")
	}
	for _, bad := range []string{
		strings.Replace(string(one), "1,257", "1,9", 1),
		strings.Replace(string(one), "1,257", "1,0257", 1),
		strings.Replace(string(one), b, "regexp:.*", 1),
		strings.Replace(string(one), `["`+b+`"]`, "[]", 1),
		strings.Replace(string(one), `"type"`, `"source":["10.0.0.1"],"type"`, 1),
	} {
		if _, _, err := gateEntryPolicy(policy, nil, []json.RawMessage{raw(bad), trap}, nil); !errors.Is(err, errEntryPolicy) {
			t.Fatal("malformed entry was widened")
		}
	}
}

func TestEntryPolicyRejectsLostTrap(t *testing.T) {
	const a = "11111111-1111-4111-8111-111111111111"
	door := json.RawMessage(`{"type":"field","vlessRoute":"1","user":["` + a + `"],"outboundTag":"one"}`)
	trap := json.RawMessage(`{"type":"field","vlessRoute":"1","outboundTag":"blocked"}`)
	exception := json.RawMessage(`{"type":"field","vlessRoute":"1","user":["` + a + `"],"domain":["domain:test"],"outboundTag":"direct"}`)
	for _, rules := range [][]json.RawMessage{
		{door}, {exception}, {trap, door},
		{door, json.RawMessage(`{"type":"field","vlessRoute":"1","network":"udp","outboundTag":"blocked"}`)},
		{door, json.RawMessage(`{"type":"field","vlessRoute":"2","outboundTag":"blocked"}`)},
		{door, trap, trap},
		{json.RawMessage(`{"type":"field","vlessRoute":"1","domain":["domain:test"],"outboundTag":"direct"}`), door, trap},
	} {
		_, err := renderMultiConfig([]InboundConfig{validInbound()}, policyUsers(), &CascadeFragments{RoutingRules: rules}, 8080, []dto.NodePolicyRule{{Action: dto.NodePolicyAction{Kind: "direct"}}}, nil)
		if !errors.Is(err, errEntryPolicy) {
			t.Fatal("incomplete entry gate was accepted")
		}
	}
}
