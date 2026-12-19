package render_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"go.yaml.in/yaml/v3"
)

type yamlBuilder func([]render.ConfigEndpoint, render.ConfigOptions) (string, error)

func dialectProxies(t *testing.T, body string) map[string]map[string]any {
	t.Helper()
	var doc struct{ Proxies []map[string]any }
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]map[string]any, len(doc.Proxies))
	for _, p := range doc.Proxies {
		name, ok := p["name"].(string)
		if !ok || out[name] != nil {
			t.Fatal("invalid or duplicated proxy name")
		}
		out[name] = p
	}
	return out
}

func TestStashProtocolFields(t *testing.T) {
	rows := defaultConfigFixtureEndpoints()
	// Stash has VMess TLS with servername and VLESS/Trojan TLS or REALITY with sni.
	rows[3].Link.SecurityLayer, rows[3].Link.SNI = "tls", "vm.example"
	rows[4].ServerDescription = "Fast lane: #2"
	body, err := render.BuildStash(rows, render.ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	proxies := dialectProxies(t, body)
	if len(proxies) != len(rows) {
		t.Fatalf("got %d of %d Stash proxies", len(proxies), len(rows))
	}
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"de-vless-xray", "sni", "www.example.com"}, {"de-vless-xray", "servername", nil},
		{"se-vmess-xray", "servername", "vm.example"}, {"se-vmess-xray", "sni", nil},
		{"pl-trojan-xray", "sni", "pl.example.com"}, {"pl-trojan-xray", "client-fingerprint", "chrome"},
		{"pl-trojan-xray", "serverDescription", "Fast lane: #2"},
		{"hy-hysteria", "auth", "p w"}, {"hy-hysteria", "password", nil}, {"hy-hysteria", "server-cert-fingerprint", "aabb"}, {"hy-hysteria", "fingerprint", nil},
		{"hy-hysteria", "ports", "20000-30000"}, {"hy-hysteria", "obfs", "salamander"},
		{"tuic-tuic", "version", 5}, {"tuic-tuic", "udp-relay-mode", nil}, {"mieru-mieru", "transport", "tcp"},
		{"stls-shadowtls", "plugin", "shadow-tls"}, {"anytls-anytls", "type", "anytls"},
		{"tg-socks-socks", "udp", false}, {"tg-http-http", "type", "http"},
	} {
		if got := proxies[tc.name][tc.key]; got != tc.value {
			t.Errorf("%s.%s = %v, want %v", tc.name, tc.key, got, tc.value)
		}
	}
	for _, block := range []string{
		`  - name: hy-hysteria
    type: hysteria2
    server: hy.example.com
    port: 443
    auth: "p w"
    obfs: salamander
    obfs-password: ob
    ports: 20000-30000
    server-cert-fingerprint: aabb
`,
		`  - name: tuic-tuic
    type: tuic
    server: tu.example.com
    port: 443
    version: 5
    uuid: 11111111-1111-4111-8111-111111111111
    password: p
    congestion-controller: bbr
    alpn: [h3]
    sni: www.example.com
    skip-cert-verify: true
`,
	} {
		if !strings.Contains(body, block) {
			t.Error("Stash spelling, quoting or field order changed")
		}
	}
	xhttp, _ := proxies["fi-xhttp-xray"]["xhttp-opts"].(map[string]any)
	if xhttp["mode"] != "stream-one" || xhttp["path"] != "/x" {
		t.Errorf("XHTTP options: %v", xhttp)
	}
}

func TestClashLegacyTransportAndTLSFields(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	vm, trojan, ss := all[3], all[4], all[8]
	vm.Link.SecurityLayer, vm.Link.SNI = "tls", "vm.example"
	chrome := "chrome"
	vm.Link.Fingerprint = &chrome
	trojan.ServerDescription = "Fast lane: #2"
	ignored := trojan
	ignored.Link.Name, ignored.Link.SecurityLayer = "plain", "none"
	// Mirrors the inputs after FORMAT_DOORS: a Trojan over cleartext passes
	// the door gate and is then omitted by the TLS-only transport row.
	rows := []render.ConfigEndpoint{vm, trojan, ss, all[13], all[14], ignored}
	body, err := render.BuildClashLegacy(rows, render.ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := dialectProxies(t, body)
	if len(p) != 5 || p["plain-xray"] != nil || strings.Contains(body, "client-fingerprint:") || strings.Contains(body, "reality-opts:") {
		t.Fatal("unexpected legacy proxy or TLS options")
	}
	if p["se-vmess-xray"]["servername"] != "vm.example" || p["pl-trojan-xray"]["sni"] != "pl.example.com" || p["pl-trojan-xray"]["servername"] != nil || p["pl-trojan-xray"]["serverDescription"] != "Fast lane: #2" {
		t.Fatal("incorrect legacy TLS fields or description")
	}
	if p["ss-shadowsocks"]["cipher"] != "chacha20-ietf-poly1305" || p["tg-socks-socks"]["type"] != "socks5" || p["tg-http-http"]["type"] != "http" {
		t.Fatal("missing legacy AEAD, SOCKS or HTTP proxy")
	}
}

func TestClashDialectsReserveNameBeforeTransport(t *testing.T) {
	for _, tc := range []struct {
		format string
		build  yamlBuilder
	}{{"stash", render.BuildStash}, {"clash-legacy", render.BuildClashLegacy}} {
		t.Run(tc.format, func(t *testing.T) {
			on := defaultConfigFixtureEndpoints()[4]
			on.Key = "transport-collision"
			off := on
			upgrade := "httpupgrade"
			off.Link.Network = &upgrade
			body, err := tc.build([]render.ConfigEndpoint{off, on}, render.ConfigOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p := dialectProxies(t, body)
			digest := sha256.Sum256([]byte(on.Key))
			name := on.Link.Name + "-xray-" + hex.EncodeToString(digest[:2])
			if len(p) != 1 || p[name] == nil || !strings.Contains(body, "      - "+name+"\n") {
				t.Fatalf("skipped transport did not reserve name; want %q", name)
			}
		})
	}
}

func TestClashDialectsTemplateIsolation(t *testing.T) {
	const own = "iceslab: {routing: preset, includeHiddenHosts: true}\nproxy-groups: [{name: Pick, type: select}]\nproxy-providers: {custom: {type: inline, iceslab: {include-proxies: true}}}\nrules: [\"MATCH,Pick\"]\n"
	builders := map[string]yamlBuilder{"mihomo": render.BuildMihomo, "stash": render.BuildStash, "clash-legacy": render.BuildClashLegacy}
	for _, format := range []string{"mihomo", "clash", "stash", "clash-legacy"} {
		f, err := render.ParseConfigFrame(format, own)
		if err != nil {
			t.Fatal(err)
		}
		if !f.IncludesHidden() || !f.UsesDomainLists() {
			t.Fatalf("lost routing or visibility policy for %s", format)
		}
		canonical := format
		if format == "clash" {
			canonical = "mihomo"
		}
		for output, build := range builders {
			e := defaultConfigFixtureEndpoints()[4]
			got, err := build([]render.ConfigEndpoint{e}, render.ConfigOptions{Frame: f, Domains: render.ConfigDomains{Proxy: []string{"service.example"}}})
			if output != canonical {
				if err == nil || got != "" {
					t.Fatalf("served %s template as %s", format, output)
				}
				continue
			}
			if err != nil || !strings.Contains(got, "  - DOMAIN-SUFFIX,service.example,Pick\n  - MATCH,Pick\n") || !strings.Contains(got, "    payload:\n      - name: pl-trojan-xray\n") || strings.Contains(got, "iceslab:") {
				t.Fatalf("%s template slots failed: %v", format, err)
			}
		}
	}
}

func TestClashDialectsBundledAndSavedDefaults(t *testing.T) {
	const saved = "iceslab: {routing: preset}\nproxies:\nproxy-groups:\n  - name: Auto\n    type: url-test\n    url: http://www.gstatic.com/generate_204\n    interval: 300\nrules: [\"MATCH,Auto\"]\n"
	for _, tc := range []struct {
		format string
		build  yamlBuilder
	}{{"stash", render.BuildStash}, {"clash-legacy", render.BuildClashLegacy}} {
		f, err := render.ParseConfigFrame(tc.format, saved)
		if err != nil {
			t.Fatal(err)
		}
		for _, eps := range [][]render.ConfigEndpoint{nil, defaultConfigFixtureEndpoints()[3:5]} {
			opts := render.ConfigOptions{RoutingPreset: "cn-split", Domains: render.ConfigDomains{Direct: []string{"full:service.example"}}}
			want, err := tc.build(eps, opts)
			if err != nil {
				t.Fatal(err)
			}
			opts.Frame = f
			got, err := tc.build(eps, opts)
			if err != nil || got != want || !strings.Contains(got, "  - DOMAIN-SUFFIX,service.example,DIRECT\n") {
				t.Fatalf("%s bundled/saved Default mismatch: %v", tc.format, err)
			}
			if len(eps) == 0 && !strings.Contains(got, "  - MATCH,DIRECT\n") {
				t.Fatal("empty group should be removed and retargeted")
			}
		}
	}
}
