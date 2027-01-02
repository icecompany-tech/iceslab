package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

// The agent is also built from a standalone Docker context. Pin both
// independent encoders to the same public wire example.
func TestEntryDrawingDigestVector(t *testing.T) {
	fragments := json.RawMessage(`{"outbounds":[{"tag":"leg-2"}],"routingRules":[],"inbounds":[]}`)
	base, err := EntryBaseDigest("legacy", fragments, nil)
	if err != nil || base != "2f01659da5341e1b5eafbca11760d95ea874a9dc152ae0931fa51e39ee9a8b2e" {
		t.Fatalf("unexpected base digest %q (%v)", base, err)
	}
	drawing := EntryDrawing{Mode: "legacy", BaseDigest: base, RoutingRules: json.RawMessage(`[{"vlessRoute":"2","user":["alice"],"outboundTag":"leg-2"}]`)}
	digest, err := EntryDrawingDigest(drawing)
	if err != nil || digest != "e9882174afa2bb00e6a8dfa799baab4eb6e29c65e5711975037239b550994aa2" {
		t.Fatalf("unexpected drawing digest %q (%v)", digest, err)
	}
	drawing.Policy = json.RawMessage("null")
	drawing.RoutingRules = json.RawMessage(`[ { "outboundTag":"leg-2", "user":["alice"], "vlessRoute":"2" } ]`)
	other, err := EntryDrawingDigest(drawing)
	if err != nil || other != digest {
		t.Fatal("equivalent drawings received different digests")
	}
	drawing.RoutingRules = json.RawMessage(`[{"port":9007199254740992}]`)
	d1, err := EntryDrawingDigest(drawing)
	drawing.RoutingRules = json.RawMessage(`[{"port":9007199254740993}]`)
	d2, err2 := EntryDrawingDigest(drawing)
	if err != nil || err2 != nil || d1 == d2 {
		t.Fatal("JSON integer precision was lost")
	}
}

func TestEntryBaseBindsHandoverTarget(t *testing.T) {
	chain := &NodeChain{Engine: "sing-box", Config: json.RawMessage(`{"outbounds":[]}`), UserCore: &ChainUserCore{Engine: "xray"}}
	fragments := json.RawMessage(`{"outbounds":[],"routingRules":[{"user":["alice"]}]}`)
	base, err := EntryBaseDigest("handover", fragments, chain)
	if err != nil {
		t.Fatal(err)
	}
	fragments = json.RawMessage(`{"routingRules":[],"outbounds":[]}`)
	other, err := EntryBaseDigest("handover", fragments, chain)
	if err != nil || base != other {
		t.Fatal("a roster-only edit changed the topology digest")
	}
	chain.Config = json.RawMessage(`{"outbounds":[{"tag":"new-exit"}]}`)
	other, err = EntryBaseDigest("handover", fragments, chain)
	if err != nil || base == other {
		t.Fatal("a new handover target kept the old topology digest")
	}
	for _, invalid := range []json.RawMessage{nil, json.RawMessage(`[]`), json.RawMessage(`null`), json.RawMessage(`{} {}`)} {
		if _, err := EntryBaseDigest("legacy", invalid, nil); err == nil {
			t.Fatal("invalid fragments accepted")
		}
	}
	for _, invalid := range []json.RawMessage{nil, json.RawMessage(`{"rules":[]}`), json.RawMessage(`null`), json.RawMessage(`[null]`), json.RawMessage(`[] []`)} {
		if _, err := EntryDrawingDigest(EntryDrawing{Mode: "legacy", BaseDigest: strings.Repeat("a", 64), RoutingRules: invalid}); err == nil {
			t.Fatal("invalid rules accepted")
		}
	}
}
