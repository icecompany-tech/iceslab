package coreinstall

import "testing"

func TestSameJSONIgnoresObjectKeyOrder(t *testing.T) {
	if !sameJSON([]byte(`{"engine":"xray","release":"1"}`), []byte(`{"release":"1","engine":"xray"}`)) {
		t.Fatal("expected equivalent intents")
	}
	if sameJSON([]byte(`{"engine":"xray"}`), []byte(`{"engine":"hysteria"}`)) {
		t.Fatal("expected different intents")
	}
}
