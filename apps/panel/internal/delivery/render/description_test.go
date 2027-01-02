package render

import (
	"encoding/base64"
	"testing"
)

func TestDescriptionPreservesVMessKeyOrder(t *testing.T) {
	const json = `{"v":"2","ps":"Узел","add":"example.test"}`
	const updated = `{"v":"2","ps":"Узел","add":"example.test","serverDescription":"Пример & <X> \"A\""}`
	uri := func(body string) string { return "vmess://" + base64.StdEncoding.EncodeToString([]byte(body)) }
	if got := LinkWithDescription(uri(json), `Пример & <X> "A"`); got != uri(updated) {
		t.Fatal("unexpected VMess bytes")
	}
	for _, s := range []string{"vless://example.test", "hysteria2://example.test#title", "tg://proxy?server=example.test#title"} {
		if LinkWithDescription(s, "Example") != s {
			t.Fatalf("unexpected description for %q", s)
		}
	}
}
