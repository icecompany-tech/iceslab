package render_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// Digests are taken from the UTF-8 documents in the blackhole Default fixture
// panel-backend/src/modules/subscription/formats/__testdata__/templates-default.golden.json.
func TestMihomoMatchesBlackholeDefault(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	own := []render.DeviceRouteRule{
		{Match: []string{"geosite:google", "example.io"}, Action: "direct"},
		{Match: []string{"10.0.0.0/8", "port:25"}, Action: "block"},
		{Match: []string{"geoip:us"}, Action: "proxy"},
	}
	domains := render.ConfigDomains{Direct: []string{"domain:direct.example", "plain.example"}, Proxy: []string{"proxied.example"}, Block: []string{"ads.example"}}
	for key, want := range map[string]string{
		"all/proxy-all":      "6ced595e11fce919f6fa2fca4c563b46c0cd54061fb384f18f0c9410901648e1",
		"all/proxy-all/cdl":  "22a3b1eea0cdaaa0951705138ac1aa9f16d55dfc88147e8e67f4dffab982f8f2",
		"all/ru-split":       "34986722033e6d835bdc630fe7b4b9659492a7ac78c7f0addd42414abf29535b",
		"all/ru-split/cdl":   "ce73e0cb47aea76be9c8bc676cd4af87f535366c6a54d079ba330be6e50814be",
		"all/cn-split":       "fa089a65f60d44ebbb76fc277fa1d6cd173a0867e38fb8c78ff319c9a5e9a693",
		"all/cn-split/cdl":   "1fdb5db6d6ff1add31f49f95291a4903e1ced2d6d5b8db866915a706ada9c349",
		"all/own":            "98561d83c5c256ed7dbea5dd43ecc40fca019fe5181a01be1fb782c23e990518",
		"all/own/cdl":        "fcb9248da1097e5ef7556bd426b137afdeeb8bbc0482bbfd724eaf0e7e654fba",
		"none/proxy-all":     "b0c64d33b298dd528965ab1884d554a1b8d46e9b84ed709794328140fafb7f35",
		"none/proxy-all/cdl": "a56cef1213a6b32a7e7a0da939e177095d3d94caef6b0298bed3457910d6da48",
		"none/ru-split":      "0b2a5aecc172cc2e82050cbd03ab7f6551e17588ed36581b8ccd7a1bf9790189",
		"none/ru-split/cdl":  "329cd95eacebf158747223ddfe2c8608c2de80c506edd7d0cc17523d77dc239a",
		"none/cn-split":      "6fda2225b1f383acc49cb30f1f600456277143aaf1e4487eda0d33e64a8b83ec",
		"none/cn-split/cdl":  "344daaafd6436c59bdf2d59a04ec61d3d6141053dc7b1246d9a9201e63d46e5b",
		"none/own":           "73302e186564f7cfeb36a2ae32691c7262f692a2899c7176d2103d3d90617e76",
		"none/own/cdl":       "43f531904188ac5b528a8ad99c960052537a523505de8a3a4f975b8461d4690c",
		"one/proxy-all":      "fda09278224baca3e1f7267a42b8430e007c321f2de27ffca67f32a3c4382eb7",
		"one/proxy-all/cdl":  "e2f2d8a9f06e336cb3f4d9422113a8c4994eeead2a2f1f57a7bc27926f8c0614",
		"one/ru-split":       "558969e0bab17578122d6d25df5428d86bbf96c284bdab3d507f948e402a377b",
		"one/ru-split/cdl":   "07a05a386ab3e0a925692ed0ff3310df2fb4a72301133db8c4eabb0714e6ca4f",
		"one/cn-split":       "d0be67aab3b61007f0e7589e36dc3e453494e297703200185c5f9165d57933a0",
		"one/cn-split/cdl":   "44b4250c80fb7d33aef5993f6dd7e95f13b80cb1fc3932374f7ddc0c181e8346",
		"one/own":            "a1cf8906dd5c559b0c11b7837f519f3d87dbfe31b3183d92e33b8147470a5138",
		"one/own/cdl":        "28930690675777b55cfd8c7761d274c3fcaff1dc80f350fe619a48608f01eb07",
	} {
		t.Run(key, func(t *testing.T) {
			parts := strings.Split(key, "/")
			endpoints := all
			switch parts[0] {
			case "none":
				endpoints = nil
			case "one":
				endpoints = all[:1]
			}
			opts := render.ConfigOptions{RoutingPreset: parts[1]}
			if parts[1] == "own" {
				opts.OwnPresetRules = own
			}
			if len(parts) == 3 {
				opts.Domains = domains
			}
			body, err := render.BuildMihomo(endpoints, opts)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(body))
			if hex.EncodeToString(sum[:]) != want {
				t.Fatalf("Default bytes differ: SHA-256 %x, want %s", sum, want)
			}
		})
	}
}

func TestMihomoTagsSkippedNetworkAndHTTPUpgrade(t *testing.T) {
	e := defaultConfigFixtureEndpoints()[0]
	e.Key = "fixture-key"
	upgrade, kcp := "httpupgrade", "kcp"
	e.Link.Network = &upgrade
	e.Link.HostHeader = "cdn.example"
	e.Link.Path = "/path?x=a&y=b"
	e.ServerDescription = "Fast lane: #1"
	off := e
	off.Link.Network = &kcp
	body, err := render.BuildMihomo([]render.ConfigEndpoint{off, e, e}, render.ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256([]byte(e.Key))
	name := e.Link.Name + "-xray-" + hex.EncodeToString(id[:2])
	for _, want := range []string{
		"    proxies:\n      - " + name + "\n      - " + name + "-2\n",
		"    network: ws\n",
		"      path: \"/path?x=a&y=b\"\n      headers:\n        Host: cdn.example\n      v2ray-http-upgrade: true\n",
		"    serverDescription: \"Fast lane: #1\"\n",
	} {
		if strings.Count(body, want) == 0 {
			t.Fatalf("missing YAML fragment: %q", want)
		}
	}
	if strings.Contains(body, "network: kcp") {
		t.Fatal("unsupported Xray transport emitted")
	}
}

func TestMihomoOwnRulesAndNoProxy(t *testing.T) {
	opts := render.ConfigOptions{
		RoutingPreset: "ru-split",
		OwnPresetRules: []render.DeviceRouteRule{
			{Match: []string{"2001:db8::1", "192.0.2.1", "port:10-20", "keyword:ads", "regexp:^a", "full:one.example", "domain:two.example"}, Action: "direct"},
			{Match: []string{"proxy.example"}, Action: "proxy"},
		},
		Domains: render.ConfigDomains{Block: []string{"keyword:blocked.example"}, Proxy: []string{"hidden.example"}},
	}
	body, err := render.BuildMihomo(nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	const rules = "rules:\n" +
		"  - DOMAIN-SUFFIX,blocked.example,REJECT\n" +
		"  - IP-CIDR6,2001:db8::1/128,DIRECT,no-resolve\n" +
		"  - IP-CIDR,192.0.2.1/32,DIRECT,no-resolve\n" +
		"  - DST-PORT,10-20,DIRECT\n" +
		"  - DOMAIN-KEYWORD,ads,DIRECT\n" +
		"  - DOMAIN-REGEX,^a,DIRECT\n" +
		"  - DOMAIN,one.example,DIRECT\n" +
		"  - DOMAIN-SUFFIX,two.example,DIRECT\n" +
		"  - MATCH,DIRECT\n"
	if !strings.HasSuffix(body, rules) || strings.Contains(body, "geo-auto-update") || strings.Contains(body, "77.88.8.8") {
		t.Fatal("unexpected rules or DNS for an own preset without proxies")
	}
	opts.OwnPresetRules = []render.DeviceRouteRule{}
	empty, err := render.BuildMihomo(nil, opts)
	if err != nil || strings.Contains(empty, "GEOSITE,") || strings.Contains(empty, "nameserver-policy:") {
		t.Fatal("empty own preset must override the built-in split preset")
	}
}

func TestMihomoLegacyObfuscationOverflow(t *testing.T) {
	for _, tc := range []struct{ raw, text, want string }{
		{"null", "Infinity", "Infinity"},
		{"null", "-Infinity", "-Infinity"},
		{"null", "", ""},
		{"null", "+Infinity", ""},
		{"null", "ordinary", ""},
		{"false", "Infinity", ""},
	} {
		e := defaultConfigFixtureEndpoints()[7]
		e.ObfsPassword = json.RawMessage(tc.raw)
		e.Hysteria.ObfsPassword = tc.text
		out, err := render.BuildMihomo([]render.ConfigEndpoint{e}, render.ConfigOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if strings.Contains(out, "    obfs:") || strings.Contains(out, "    obfs-password:") {
				t.Errorf("unexpected obfuscation for raw %s, text %q", tc.raw, tc.text)
			}
		} else if !strings.Contains(out, "    obfs: salamander\n    obfs-password: "+tc.want+"\n") {
			t.Errorf("missing obfuscation for raw %s, text %q", tc.raw, tc.text)
		}
	}
}

func TestMihomoLegacyObfuscationScalar(t *testing.T) {
	e := defaultConfigFixtureEndpoints()[7]
	for _, row := range []struct{ raw, want string }{
		{"true", "    obfs-password: true\n"},
		{"1e21", "    obfs-password: 1e+21\n"},
		{`"1e+21"`, "    obfs-password: \"1e+21\"\n"},
		{"0", ""}, {"false", ""}, {`""`, ""},
	} {
		e.ObfsPassword = json.RawMessage(row.raw)
		out, err := render.BuildMihomo([]render.ConfigEndpoint{e}, render.ConfigOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if row.want == "" {
			if strings.Contains(out, "    obfs:") {
				t.Fatalf("unexpected obfs for %s", row.raw)
			}
		} else if !strings.Contains(out, row.want) {
			t.Fatalf("incorrect obfs for %s", row.raw)
		}
	}
	e.ObfsPassword = json.RawMessage(`{}`)
	if out, err := render.BuildMihomo([]render.ConfigEndpoint{e}, render.ConfigOptions{}); err == nil || out != "" {
		t.Fatal("invalid legacy setting should fail without returning a partial YAML document")
	}
}
