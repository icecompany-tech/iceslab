package render_test

import (
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestMihomoSavedDefault(t *testing.T) {
	const body = "# Default after an operator save\niceslab: {routing: preset}\nproxies:\nproxy-groups:\n  - name: Auto\n    type: url-test\n    url: http://www.gstatic.com/generate_204\n    interval: 300\nrules:\n  - MATCH,Auto\n"
	for _, format := range []string{"mihomo", "clash"} {
		frame, err := render.ParseConfigFrame(format, body)
		if err != nil || frame.IncludesHidden() {
			t.Fatalf("saved Default: %v", err)
		}
		for _, endpoints := range [][]render.ConfigEndpoint{nil, defaultConfigFixtureEndpoints()} {
			opts := render.ConfigOptions{RoutingPreset: "ru-split", Domains: render.ConfigDomains{Proxy: []string{"private.example"}}}
			want, err := render.BuildMihomo(endpoints, opts)
			if err != nil {
				t.Fatal(err)
			}
			opts.Frame = frame
			got, err := render.BuildMihomo(endpoints, opts)
			if err != nil || got != want {
				t.Fatalf("saved and bundled Default differ (%s, %d endpoints): %v", format, len(endpoints), err)
			}
		}
	}
}

func TestMihomoNamedFrame(t *testing.T) {
	const body = `# style and comments are re-emitted from parsed data
mixed-port: 7890
description: 'quoted: "example"'
dns: {enable: true}
iceslab: {routing: preset, includeHiddenHosts: true}
geox-url: {}
proxies:
  - {name: Local, type: direct}
proxy-groups:
  - name: Pick
    proxies: [Nobody, DIRECT]
    type: select
  - name: Nobody
    iceslab: {include-proxies: false}
  - name: Fed
    use: [ours]
    iceslab: {include-proxies: false}
proxy-providers:
  ours:
    type: inline
    payload: [replaced]
    iceslab: {include-proxies: true}
rules:
  - IP-CIDR,10.0.0.0/8,Nobody,no-resolve
  - MATCH,Pick
`
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil || !frame.IncludesHidden() {
		t.Fatalf("named frame/hidden: %v", err)
	}
	ep := render.ConfigEndpoint{Protocol: "mieru", Link: render.RealityLink{Name: "One", Host: "node.example", Port: 443}, Username: "alice", Password: "pw"}
	opts := render.ConfigOptions{Frame: frame, Domains: render.ConfigDomains{Proxy: []string{"domain:test.example"}}}
	want := `mixed-port: 7890
description: 'quoted: "example"'
dns:
  enable: true
geox-url: {}
proxies:
  - name: Local
    type: direct
  - name: One-mieru
    type: mieru
    server: node.example
    port: 443
    transport: TCP
    username: alice
    password: pw

proxy-groups:
  - name: Pick
    proxies:
      - DIRECT
      - One-mieru
    type: select
  - name: Fed
    use:
      - ours
    proxies: []

proxy-providers:
  ours:
    type: inline
    payload:
      - name: One-mieru
        type: mieru
        server: node.example
        port: 443
        transport: TCP
        username: alice
        password: pw
rules:
  - DOMAIN-SUFFIX,test.example,Pick
  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve
  - MATCH,Pick
`
	for range 2 {
		got, err := render.BuildMihomo([]render.ConfigEndpoint{ep}, opts)
		if err != nil || got != want {
			t.Errorf("named template output differs: %v\n%s", err, got)
		}
	}
	empty, err := render.BuildMihomo(nil, opts)
	if err != nil || strings.Contains(empty, "One-mieru") || strings.Contains(empty, "DOMAIN-SUFFIX,test.example") || !strings.Contains(empty, "    payload: []\n") {
		t.Error("empty request reused data from a previous render")
	}
}

func TestMihomoFrameWithoutRouting(t *testing.T) {
	const body = "rules: [\"MATCH,DIRECT\"]\nlog-level: warn\nprofile: { store-selected: true, names: [yes, 007, 'true', ''], message: \"first\\nsecond\\n\" }\n"
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil {
		t.Fatal(err)
	}
	want := "rules:\n  - MATCH,DIRECT\nlog-level: warn\nprofile:\n  store-selected: true\n  names:\n    - yes\n    - 7\n    - \"true\"\n    - \"\"\n  message: |\n    first\n    second\nproxies:\n  []\n\n"
	got, err := render.BuildMihomo(nil, render.ConfigOptions{Frame: frame, RoutingPreset: "cn-split"})
	if err != nil || got != want {
		t.Fatalf("implicit proxies, scalar typing or routing: %v\n%s", err, got)
	}
}

func TestMihomoGroupSelectionAndRemoval(t *testing.T) {
	const body = `proxy-groups:
  - {name: Single, proxies: [DIRECT], iceslab: {select-random-proxy: true, shuffle-proxies-order: true}}
  - {name: SomeOrder, iceslab: {shuffle-proxies-order: true}}
  - {name: NoNodes, iceslab: {include-proxies: false, select-random-proxy: true}}
  - {name: Kept, proxies: [NoNodes], iceslab: {include-proxies: false}}
  - {name: FromClient, include-all-providers: true, iceslab: {include-proxies: false}}
rules: ["MATCH,NoNodes"]
`
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil {
		t.Fatal(err)
	}
	var endpoints []render.ConfigEndpoint
	for _, name := range []string{"First", "Next", "Last"} {
		endpoints = append(endpoints, render.ConfigEndpoint{Protocol: "mieru", Link: render.RealityLink{Name: name, Host: "node.example", Port: 443}})
	}
	got, err := render.BuildMihomo(endpoints, render.ConfigOptions{Frame: frame})
	if err != nil {
		t.Fatal(err)
	}
	single, afterSingle, ok := strings.Cut(got, "  - name: SomeOrder\n")
	shuffled, afterBoth, ok2 := strings.Cut(afterSingle, "  - name: Kept\n")
	if !ok || !ok2 || strings.Count(single, "-mieru\n") != 1 || !strings.Contains(single, "      - DIRECT\n") || !strings.HasPrefix(afterBoth, "    proxies: []\n") || strings.Contains(got, "NoNodes") || !strings.Contains(got, "include-all-providers: true\n    proxies: []\n") || !strings.Contains(got, "  - MATCH,DIRECT\n") {
		t.Fatalf("unexpected groups or rule:\n%s", got)
	}
	for _, name := range []string{"First", "Next", "Last"} {
		if strings.Count(shuffled, "      - "+name+"-mieru\n") != 1 {
			t.Errorf("shuffled group lost or duplicated %s", name)
		}
	}
}

func TestMihomoFrameRefusesAmbiguousInput(t *testing.T) {
	for _, body := range []string{
		"iceslab: {includeHiddenHosts: 'true'}\n",
		"a: 1\na: 2\n",
		"%YAML 1.1\n---\na: yes\n",
		"root: [\n",
		"---\na: 1\n---\nb: 2\n",
		"a: &cycle [*cycle]\n",
		"one: &a [1]\ntwo: &b [*a]\nthree: *b\n",
		"source: &group {name: G, proxies: [DIRECT]}\nproxy-groups: [*group]\n",
		"tagged: !opaque 'x'\n",
		"proxy-groups: [{name: Pick, iceslab: {unknown: true}}]\n",
	} {
		f, err := render.ParseConfigFrame("mihomo", body)
		if err == nil || f != nil {
			t.Errorf("accepted ambiguous frame: %q", body)
		}
	}
	f, err := render.ParseConfigFrame("singbox", "{}")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := render.BuildMihomo(nil, render.ConfigOptions{Frame: f}); err == nil || got != "" {
		t.Error("foreign frame returned a Mihomo attachment")
	}
}

func TestMihomoYAML12TagsAndSharedGroupMembers(t *testing.T) {
	const body = `# template saved by the operator
%YAML 1.2 # the default core schema
---
!!map
external-controller: !!str 001
members: &members !!seq [DIRECT, !!str true]
proxy-groups: !!seq
  - !!map {name: First, proxies: *members}
  - !!map {name: Second, proxies: *members}
rules: []
`
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil {
		t.Fatal(err)
	}
	want := `external-controller: "001"
members:
  - DIRECT
  - "true"
proxy-groups:
  - name: First
    proxies:
      - DIRECT
      - "true"
  - name: Second
    proxies:
      - DIRECT
      - "true"

rules: []
proxies:
  []

`
	got, err := render.BuildMihomo(nil, render.ConfigOptions{Frame: frame})
	if err != nil || got != want {
		t.Fatalf("tagged frame or independently written group members: %v\n%s", err, got)
	}
	for _, bad := range []string{
		"%YAML 1.2\nroot: missing-document-start\n", "%YAML 1.2\n%YAML 1.2\n---\nroot: value\n",
		"root: !!seq text\n", "root: !!str [text]\n",
		"iceslab: {includeHiddenHosts: !!str true}\n",
	} {
		if f, err := render.ParseConfigFrame("mihomo", bad); err == nil || f != nil {
			t.Errorf("accepted invalid directive or tag: %q", bad)
		}
	}
}

func TestMihomoSharedDNSResolvers(t *testing.T) {
	const body = "dns:\n  nameserver: &resolvers [1.1.1.1, 9.9.9.9]\n  fallback: *resolvers\n"
	const want = "dns:\n  nameserver: &a1\n    - 1.1.1.1\n    - 9.9.9.9\n  fallback: *a1\nproxies:\n  []\n\n"
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := render.BuildMihomo(nil, render.ConfigOptions{Frame: frame})
	if err != nil || got != want {
		t.Fatalf("shared DNS resolvers: %v\n%s", err, got)
	}
}

func TestMihomoIndependentProviderPayloads(t *testing.T) {
	const body = "proxy-providers:\n  first: {iceslab: {include-proxies: true}}\n  second: {iceslab: {include-proxies: true}}\n"
	frame, err := render.ParseConfigFrame("mihomo", body)
	if err != nil {
		t.Fatal(err)
	}
	ep := render.ConfigEndpoint{Protocol: "mieru", Link: render.RealityLink{Name: "One", Host: "node.example", Port: 443}}
	got, err := render.BuildMihomo([]render.ConfigEndpoint{ep}, render.ConfigOptions{Frame: frame})
	if err != nil || strings.Count(got, "    payload:\n      - name: One-mieru\n") != 2 || strings.Contains(got, "&a1") {
		t.Fatalf("provider payload sharing: %v\n%s", err, got)
	}
}

func TestMihomoDNSAliasScope(t *testing.T) {
	const body = `dns:
  nameserver: &resolvers [1.1.1.1, 9.9.9.9]
  another: &empty []
  another-copy: *empty
  fallback: *resolvers
  fallback-again: *resolvers
independent: *resolvers
profile:
  left: *resolvers
  right: *resolvers
`
	want := `dns:
  nameserver: &a2
    - 1.1.1.1
    - 9.9.9.9
  another: &a1 []
  another-copy: *a1
  fallback: *a2
  fallback-again: *a2
independent:
  - 1.1.1.1
  - 9.9.9.9
profile:
  left: &a1
    - 1.1.1.1
    - 9.9.9.9
  right: *a1
proxies:
  []

`
	frame, err := render.ParseConfigFrame("clash", body)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := render.BuildMihomo(nil, render.ConfigOptions{Frame: frame})
		if err != nil || got != want {
			t.Fatalf("shared resolvers or anchor scope: %v\n%s", err, got)
		}
	}
}

func TestMihomoLimitsOutputBeforeReturn(t *testing.T) {
	var body strings.Builder
	body.WriteString("proxy-groups:\n")
	for range 1024 {
		body.WriteString("  - {name: G, type: select}\n")
	}
	frame, err := render.ParseConfigFrame("mihomo", body.String())
	if err != nil {
		t.Fatal(err)
	}
	ep := render.ConfigEndpoint{Protocol: "mieru", Link: render.RealityLink{Name: strings.Repeat("x", 32<<10), Host: "node.example", Port: 443}}
	got, err := render.BuildMihomo([]render.ConfigEndpoint{ep}, render.ConfigOptions{Frame: frame})
	if err == nil || got != "" {
		t.Error("large expanded attachment should fail without returning a partial document")
	}
}

func TestMihomoRejectsExcessiveAliasCount(t *testing.T) {
	body := "base: &items [DIRECT]\nrows:\n" + strings.Repeat("  - *items\n", 100)
	if f, err := render.ParseConfigFrame("mihomo", body); err == nil || f != nil {
		t.Error("accepted over-budget alias expansion")
	}
}
