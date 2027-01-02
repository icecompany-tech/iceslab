package render

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestBaseProfileRules(t *testing.T) {
	const trap = `{"type":"field","outboundTag":"blocked","vlessRoute":"1,5889"}`
	const start = `{"inbounds":[],"routingRules":[{"outboundTag":"cascade-link-out-chain-d1","vlessRoute":"1"},{"outboundTag":"cascade-link-out-chain-d1-p23","vlessRoute":"5889"}`
	raw, err := baseProfileRules(json.RawMessage(start + "," + trap + "]}"))
	var out struct{ RoutingRules []json.RawMessage }
	if err != nil || json.Unmarshal(raw, &out) != nil || len(out.RoutingRules) != 2 || !bytes.Contains(out.RoutingRules[0], []byte("chain-d1\"")) || string(out.RoutingRules[1]) != trap {
		t.Fatal("ordinary or trap changed")
	}
	if _, err = baseProfileRules(json.RawMessage(start + "]}")); err == nil {
		t.Fatal("missing trap accepted")
	}
	twice, err := baseProfileRules(raw)
	if err != nil || !bytes.Equal(twice, raw) {
		t.Fatal("plain push changed")
	}
}
