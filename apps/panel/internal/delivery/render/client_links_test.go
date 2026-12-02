package render_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestClientLinksInRawAndPlain(t *testing.T) {
	const uuid = "fixture-uuid"
	const host = "node.example"
	const tag = "A #!\u2603"
	cases := []struct{ name, uri, want string }{
		{"tuic overrides", (render.TUICOptions{ServerName: "a b~", CongestionControl: "new_reno"}).URI(host, 7443, uuid, tag),
			"tuic://fixture-uuid:vULrCoCv0AdmqRVoUxeccRkus1elysoYepHbGBanHgY@node.example:7443?sni=a+b%7E&congestion_control=new_reno&alpn=h3&udp_relay_mode=native&allow_insecure=1#A%20%23!%E2%98%83"},
		{"anytls override", (render.AnyTLSOptions{ServerName: "a b~"}).URI(host, 8443, uuid, tag),
			"anytls://Zdrw38YVa-IdbYrZPL3kDJjtKpIhQqyMVDEMvJJ7ZqE@node.example:8443?sni=a+b%7E&insecure=1#A%20%23!%E2%98%83"},
		{"mieru", (render.MieruOptions{MTU: 1400}).URI(host, 2012, "user +~!", "x:/@", tag),
			"mieru://x%3A%2F%40@node.example:2012?mtu=1400&user=user+%2B%7E%21#A%20%23!%E2%98%83"},
		{"naive", render.NaiveURI(host, 443, "user +~!", "p@:/", tag),
			"naive+https://user%20%2B~!:p%40%3A%2F@node.example:443?padding=true#A%20%23!%E2%98%83"},
		{"telegram", render.MTProtoURI("2001:db8::1", 443, "ee00"),
			"tg://proxy?server=2001%3Adb8%3A%3A1&port=443&secret=ee00"},
	}
	var uris, lines []string
	for _, c := range cases {
		if c.uri != c.want {
			t.Errorf("%s: got %q, want %q", c.name, c.uri, c.want)
		}
		uris = append(uris, c.uri)
		lines = append(lines, c.want)
	}
	body, err := base64.StdEncoding.DecodeString(render.PlainList(uris))
	if err != nil || string(body) != strings.Join(lines, "\n") {
		t.Fatal("decoded plain subscription does not match the five raw lines")
	}
}

func TestClientLinkDefaultsAndEmptyNames(t *testing.T) {
	const uuid = "fixture-uuid"
	cases := []struct{ uri, want string }{
		{(render.TUICOptions{}).URI("h", 1, uuid, ""), "tuic://fixture-uuid:vULrCoCv0AdmqRVoUxeccRkus1elysoYepHbGBanHgY@h:1?sni=www.bing.com&congestion_control=bbr&alpn=h3&udp_relay_mode=native&allow_insecure=1"},
		{(render.AnyTLSOptions{}).URI("h", 2, uuid, ""), "anytls://Zdrw38YVa-IdbYrZPL3kDJjtKpIhQqyMVDEMvJJ7ZqE@h:2?sni=www.bing.com&insecure=1"},
		{(render.MieruOptions{}).URI("h", 3, "", uuid, ""), "mieru://fixture-uuid@h:3?user=#"},
		{render.NaiveURI("h", 4, "user", "fixture", ""), "naive+https://user:fixture@h:4?padding=true#"},
	}
	for _, c := range cases {
		if c.uri != c.want {
			t.Errorf("got %q, want %q", c.uri, c.want)
		}
	}
}

func TestMTProtoBindingSecretAndRemark(t *testing.T) {
	const domain = "t\u00e4st.example"
	const binding = "fixture-binding"
	const want = "ee4630884c7e4ae8ad8b4e6d68430ddd7c74c3a473742e6578616d706c65"
	if secret := render.MTProtoSecret(binding, domain); secret != want {
		t.Fatal("MTProto client secret differs from the synthetic UTF-8 vector")
	}
	if render.MTProtoSecret(binding, "other.example") == want || render.MTProtoSecret("second-binding", domain) == want {
		t.Fatal("changing the domain or binding did not rotate the synthetic secret")
	}
	uri := render.MTProtoURI("host", 443, want)
	const original = "tg://proxy?server=host&port=443&secret=" + want
	if uri != original || render.WithRemark(uri, "same #2") != original+"#same%20%232" {
		t.Fatal("expected a bare native link before general label disambiguation")
	}
}
