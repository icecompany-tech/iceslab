package render_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// SHA-256 of each saved TypeScript result (including the final LF) in
// formats/__testdata__/templates-default.golden.json. The input matrix is
// templates-golden.cases.ts, including its expansion of the two cascade routes.
func TestXrayConfigsMatchBlackholeDefaultGolden(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	all[5].Key = "n|cz-cascade|cz.example.com|443|xray|raw|route-1"
	all[6].Key = "n|cz-cascade|cz.example.com|443|xray|raw|route-2"
	all[7].XrayDownMbps = "100"
	for key, want := range map[string]string{
		"xrayjson/all/proxy-all":                    "147f761ab4989b1fa207f92f11965930b4cb1a3407e47147806bbebdc5de8234",
		"xrayjson/all/proxy-all/balancer":           "af6391b5cc569158ab8a9048be384333d3c7d69fb757b8c654ef3fd474683bb8",
		"xrayjson/all/proxy-all/all-options":        "c99f177f0fc32197928a3d922726ef8fe5448ba085f684fdcdd120a595a3bba3",
		"xrayjson-array/all/proxy-all":              "064b9ddb3aa4f39595419e59aa419a90f8ae1187e453d62f58b93a171393e197",
		"xrayjson-array/all/proxy-all/all-options":  "df64b84249a5f579e146562bd4ba0943ce2439d2e79cc7d94c6ef0e4199b920b",
		"xrayjson/all/ru-split":                     "53c76af4c6832a1500c82ea98e82aa03f8198c1b414755ea763befe60fe6085b",
		"xrayjson/all/ru-split/balancer":            "820ca94e3b6143f28a189f1d4f94d56f722253df21c5ea0700d581c5848e5b6d",
		"xrayjson/all/ru-split/all-options":         "6a7837fe1afb82f739fcdd0e2a306767eb6727d1f6b6093b4f066180cd473e8b",
		"xrayjson-array/all/ru-split":               "14b58fa009131bc67ecdaa37ac1b517665bf16dfed0fd54335d9c07fe20c7b67",
		"xrayjson-array/all/ru-split/all-options":   "c94e882c19759faf78910fdd33f0dee45f8bde53a6e538497fc6077112678195",
		"xrayjson/all/cn-split":                     "78cfd1ed388dd30c57dac06b800453536c22b0bbb48fddfe11a578a4838a5e81",
		"xrayjson/all/cn-split/balancer":            "ea6cbd1d8c4eb867ab1623574d01ce748bea9625036b199ace3f02a02f5fc1bb",
		"xrayjson/all/cn-split/all-options":         "ad44a3b6753c0710623e0333385d7458e6004dfb417434c8257360c9b140beb0",
		"xrayjson-array/all/cn-split":               "b1f53a650986f9a4c8a84e993d636246f5e519391421cabc82112c28c8acddc0",
		"xrayjson-array/all/cn-split/all-options":   "49d564cc2acab13998b1fe8d3cb3229eb8151819154970c275e4a48ec8466a4b",
		"xrayjson/all/own":                          "8d8e5768dcd5c16600fce5f36b0204a4b1e813d837e2991dcce027917d15d4d8",
		"xrayjson/all/own/balancer":                 "6afdf8399856cb09ce0c1ce42bac1567569f738195c8cf8601334fd011340318",
		"xrayjson/all/own/all-options":              "362144fa35a9565822031343e38e0a0deb5ebb2569e9d2a5a8efe1bcc21ac847",
		"xrayjson-array/all/own":                    "e194a88edcb4b4beb5b1cd7e39f680574fd0fc0be57d298e0bc242a7a3353d68",
		"xrayjson-array/all/own/all-options":        "0296909ac91f6f394af73fefb24e4e2d40f65fb91f40465b22c73266f0e9c62d",
		"xrayjson/none/proxy-all":                   "678e7f9cd505f9b86132ee2a4746bd998e30b58d879e9c3cf44d885db49f687f",
		"xrayjson/none/proxy-all/balancer":          "678e7f9cd505f9b86132ee2a4746bd998e30b58d879e9c3cf44d885db49f687f",
		"xrayjson/none/proxy-all/all-options":       "93a6b5d3e1cc873fcb816afba0076fc5a44b382f24c8cbc5116361a4d5a85694",
		"xrayjson-array/none/proxy-all":             "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson-array/none/proxy-all/all-options": "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson/none/ru-split":                    "2c3c282678802aa7c9b5ca49f8212354eb7c06323a1d484b380bcdf6403134c0",
		"xrayjson/none/ru-split/balancer":           "2c3c282678802aa7c9b5ca49f8212354eb7c06323a1d484b380bcdf6403134c0",
		"xrayjson/none/ru-split/all-options":        "6dd6f0a8eddc7b67c1d8d0adbf73e5f1dfa96b0ab69f391174b90597585ef684",
		"xrayjson-array/none/ru-split":              "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson-array/none/ru-split/all-options":  "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson/none/cn-split":                    "874d3a49f9821ee804d81f3faeab867e594b84645b0fa5e95ba3f73eb8d46007",
		"xrayjson/none/cn-split/balancer":           "874d3a49f9821ee804d81f3faeab867e594b84645b0fa5e95ba3f73eb8d46007",
		"xrayjson/none/cn-split/all-options":        "ad187a30fe4bbc9d472be8d3daf08ff06603aeb0c48725b0294197d62f2dc66e",
		"xrayjson-array/none/cn-split":              "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson-array/none/cn-split/all-options":  "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson/none/own":                         "81ac3e259c8f3c000b89d9bcc56438f3c51a1f3fc10e6d3ac455d01433697391",
		"xrayjson/none/own/balancer":                "81ac3e259c8f3c000b89d9bcc56438f3c51a1f3fc10e6d3ac455d01433697391",
		"xrayjson/none/own/all-options":             "5477406ab795b9be9b1fa60de08f404f8534c38e4609a5d87bbb5fe26bdd6e71",
		"xrayjson-array/none/own":                   "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson-array/none/own/all-options":       "37517e5f3dc66819f61f5a7bb8ace1921282415f10551d2defa5c3eb0985b570",
		"xrayjson/one/proxy-all":                    "93f703b80cbcb3e20ab46c679d39f65ffa482689bc66780b3b81cfa26b9d404a",
		"xrayjson/one/proxy-all/balancer":           "93f703b80cbcb3e20ab46c679d39f65ffa482689bc66780b3b81cfa26b9d404a",
		"xrayjson/one/proxy-all/all-options":        "0afaf1ff8a6f5dbe71caeb75ad261f00a58c82b73cde801cccbcbfaad6eb6274",
		"xrayjson-array/one/proxy-all":              "7003c9ab1b00fa214fc1ad693f5d5e927441eaee0dbd5888f4ea772737ee45eb",
		"xrayjson-array/one/proxy-all/all-options":  "80dcd0e6c081860425d6a6ba141fa690dbf8253eb1b46d99a985d9c763f43552",
		"xrayjson/one/ru-split":                     "6887e1cd6a83557a8f18f43f59461f6639ca00de6be89d01bdf33ad76e3297ab",
		"xrayjson/one/ru-split/balancer":            "6887e1cd6a83557a8f18f43f59461f6639ca00de6be89d01bdf33ad76e3297ab",
		"xrayjson/one/ru-split/all-options":         "20c47ff703ca15a38e15ddff8deb153c10c94253192d17b5db08b106ee9c8fa3",
		"xrayjson-array/one/ru-split":               "db14b2aba3cb54c4276768973cfa7ed306411c2f284e90b6a425ac2d5aabc773",
		"xrayjson-array/one/ru-split/all-options":   "faa4a54e1ef7538adef7a615618cec5c0cfa976f6e75e4eb8653ff0d7190e541",
		"xrayjson/one/cn-split":                     "9749799ca8746d37ec2fc7e123c043a1a8fd6b8681db82f98a3caf0121946971",
		"xrayjson/one/cn-split/balancer":            "9749799ca8746d37ec2fc7e123c043a1a8fd6b8681db82f98a3caf0121946971",
		"xrayjson/one/cn-split/all-options":         "b30285c229c3cbe0b17a30b7363c51ab63bc85a9d196e59ae8e2b0aa4c333c66",
		"xrayjson-array/one/cn-split":               "f3673d1e7e0eaefc569b875a8a103ebf29886057cfddf1dd44d5b54c33c1009a",
		"xrayjson-array/one/cn-split/all-options":   "8c67dedd89f7558670bd68be706a681b1f70294dc75c6ccf86f13d168f123dfd",
		"xrayjson/one/own":                          "0932332de0ddad672d918a8771aacbfcdf9520dcc9db1bb3ea546571d19148f4",
		"xrayjson/one/own/balancer":                 "0932332de0ddad672d918a8771aacbfcdf9520dcc9db1bb3ea546571d19148f4",
		"xrayjson/one/own/all-options":              "5bcdd66a1219aef90cb988727cb6af186a3e554384606eb719e100cf14faf026",
		"xrayjson-array/one/own":                    "2062dc6ffd1b692a3810e1e98a8713792fe1d82ea4c4e630618b05810e1e9b2e",
		"xrayjson-array/one/own/all-options":        "605a36031e0dfeaf9daa12de716f4dc0022cae5e414de01a32bc9c0e7c0af353",
	} {
		t.Run(key, func(t *testing.T) {
			parts := strings.Split(key, "/")
			peers := map[string][]render.ConfigEndpoint{"all": all, "one": all[:1], "none": nil}[parts[1]]
			opts := render.ConfigOptions{RoutingPreset: parts[2]}
			if parts[2] == "own" {
				opts.RoutingPreset = ""
				opts.OwnPresetRules = []render.DeviceRouteRule{
					{Match: []string{"geosite:google", "example.io"}, Action: "direct"},
					{Match: []string{"10.0.0.0/8", "port:25"}, Action: "block"},
					{Match: []string{"geoip:us"}, Action: "proxy"},
				}
			}
			if len(parts) == 4 {
				if parts[3] == "balancer" {
					opts.Bundle = "balancer"
				} else {
					opts.TLSFragment = true
					opts.Domains = render.ConfigDomains{Direct: []string{"domain:direct.example", "plain.example"}, Proxy: []string{"proxied.example"}, Block: []string{"ads.example"}}
					opts.CustomRules = []json.RawMessage{json.RawMessage(`{"type":"field","domain":["geosite:netflix"],"outboundTag":"direct"}`)}
				}
			}
			build := render.BuildXrayJSON
			if parts[0] == "xrayjson-array" {
				build = render.BuildXrayJSONArray
			}
			got, err := build(peers, opts)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(got))
			if hash := hex.EncodeToString(sum[:]); hash != want {
				t.Fatalf("golden digest = %s; want %s", hash, want)
			}
		})
	}
}

func TestXraySavedFramesOwnMetadataAndOrdering(t *testing.T) {
	const body = `{"iceslab":{"includeHiddenHosts":true},"tail":1,"remarks":"placeholder","meta":{"owner":"keep","serverDescription":"old"},
"outbounds":[{"tag":"manual"}],"routing":{"other":true,"domainStrategy":null,"balancers":[{"tag":"my-balancer"}],"rules":[{"own":1}]},"dns":null}`
	opts := render.ConfigOptions{RoutingPreset: "ru-split", TLSFragment: true, Bundle: "balancer", CustomRules: []json.RawMessage{json.RawMessage(`{"ignore":true}`)}}
	peers := defaultConfigFixtureEndpoints()[:2]
	for _, fmt := range []string{"xrayjson", "xrayjson-array"} {
		f, err := render.ParseConfigFrame(fmt, body)
		if err != nil || !f.IncludesHidden() || f.UsesDomainLists() {
			t.Fatal("custom frame metadata", err)
		}
		opts.Frame = f
		build := render.BuildXrayJSON
		if fmt == "xrayjson-array" {
			build = render.BuildXrayJSONArray
		}
		peers[0].ServerDescription = "per endpoint"
		got, err := build(peers, opts)
		if err != nil || !json.Valid([]byte(got)) || strings.Contains(got, "iceslab") || strings.Contains(got, "geosite:") || strings.Contains(got, "ignore") || !strings.Contains(got, `"domainStrategy": "AsIs"`) || !strings.Contains(got, `"dns": null`) || !strings.Contains(got, `"tag": "manual"`) {
			t.Fatal("frame's own settings", err)
		}
		if fmt == "xrayjson-array" {
			if !strings.HasPrefix(got, "[\n  {\n    \"remarks\": \"de-vless\",\n    \"meta\": {") || strings.Count(got, "per endpoint") != 1 || strings.Count(got, `"serverDescription": "old"`) != 1 || strings.Contains(got, "balancer-auto") {
				t.Fatal("per-endpoint remarks or metadata")
			}
			repeat, err := build(peers, opts)
			if err != nil || repeat != got {
				t.Fatal("mutable saved frame", err)
			}
		} else if !strings.Contains(got, "balancer-auto") || strings.Index(got, "balancer-auto") > strings.Index(got, "my-balancer") || strings.Contains(got, "per endpoint") || !strings.Contains(got, `"remarks": "placeholder"`) {
			t.Fatal("single config balancer/metadata")
		}
	}
}

func TestXraySavedRoutingAndZeroEndpoints(t *testing.T) {
	f, err := render.ParseConfigFrame("xrayjson", `{"iceslab":{"routing":"preset"},"custom":0,"log":{},"x":"after","outbounds":[1],"routing":{"extra":"value","rules":[{"last":"own"}]}}`)
	if err != nil || !f.UsesDomainLists() {
		t.Fatal(err)
	}
	opts := render.ConfigOptions{Frame: f, RoutingPreset: "cn-split", Bundle: "balancer", TLSFragment: true, CustomRules: []json.RawMessage{json.RawMessage(`[{"custom":"raw"}]`)}, Domains: render.ConfigDomains{Direct: []string{"local"}, Proxy: []string{"missing-proxy"}}}
	got, err := render.BuildXrayJSON(nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	last := -1
	for _, marker := range []string{`"custom": 0`, `"log": {}`, `"dns": {`, `"x": "after"`, `"domainStrategy": "IPIfNonMatch"`, `"extra": "value"`, `"custom": "raw"`, `"local"`, `"geosite:category-ads-all"`, `"last": "own"`, `"network": "tcp,udp"`} {
		i := strings.Index(got, marker)
		if i <= last {
			t.Fatalf("wrong order or missing %s", marker)
		}
		last = i
	}
	if strings.Contains(got, "missing-proxy") || strings.Contains(got, "fragment") || strings.Contains(got, "observatory") {
		t.Fatal("zero endpoints allocated proxy pieces")
	}
	if text, err := render.BuildXrayJSONArray(nil, render.ConfigOptions{}); err != nil || text != "[]\n" {
		t.Fatal("empty array", err)
	}
}

func TestXrayArrayLegacyTransportsAndPins(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	hy, vmess := all[7], all[3]
	hy.XrayUpMbps, hy.XrayDownMbps = "0", "100"
	mode, network := "", "xhttp"
	vmess.XHTTPMode, vmess.Link.Network = &mode, &network
	invalid := vmess
	unknown := "unknown"
	invalid.Link.Network = &unknown
	kcp := vmess
	k := "kcp"
	kcp.Link.Network = &k
	opts := render.ConfigOptions{TLSFragment: true}
	got, err := render.BuildXrayJSONArray([]render.ConfigEndpoint{hy, vmess, kcp, invalid, all[13]}, opts)
	if err != nil || strings.Count(got, `"remarks":`) != 4 || !strings.Contains(got, `"mode": ""`) || !strings.Contains(got, `"kcpSettings": {}`) || !strings.Contains(got, `"up": "0mbps"`) || !strings.Contains(got, `"down": "100mbps"`) || !strings.Contains(got, `"pinnedPeerCertSha256": "aabb"`) || strings.Contains(got, "salamander") {
		t.Fatal("HY2 and legacy transports", err)
	}
	// SOCKS/HTTP keep the fragment outbound but never attach sockopt to their door.
	if strings.Count(got, `"dialerProxy":`) != 2 || strings.Count(got, `"tag": "fragment"`) != 3 {
		t.Fatal("plain-door fragmentation")
	}
	hy.CertServerName = ""
	if text, err := render.BuildXrayJSONArray([]render.ConfigEndpoint{hy}, opts); err == nil || text != "" {
		t.Fatal("incomplete pin emitted")
	}
}

func TestXrayDuplicateIdentityInSingleConfig(t *testing.T) {
	e := defaultConfigFixtureEndpoints()[0]
	e.Key = "same"
	sum := sha256.Sum256([]byte(e.Key))
	id := hex.EncodeToString(sum[:4])
	first := "proxy-" + id
	got, err := render.BuildXrayJSON([]render.ConfigEndpoint{e, e, e}, render.ConfigOptions{Bundle: "balancer"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{first, first + "-" + id[:4], first + "-" + id[:4] + "-2"} {
		if strings.Count(got, `"`+tag+`"`) != 3 {
			t.Fatal("unmatched balancer/observatory tag", tag)
		}
	}
}

func TestXrayEmptyArraySkipsPanelRules(t *testing.T) {
	deep := json.RawMessage(`{"nested":` + strings.Repeat("[", 140) + "0" + strings.Repeat("]", 140) + "}")
	opts := render.ConfigOptions{CustomRules: []json.RawMessage{deep}}
	unserved := []render.ConfigEndpoint{{Protocol: "tuic"}, {Protocol: "xray", Subprotocol: "obsolete"}}
	if body, err := render.BuildXrayJSONArray(unserved, opts); err != nil || body != "[]\n" {
		t.Fatal("empty array depended on unused routing", err)
	}
	if body, err := render.BuildXrayJSONArray(defaultConfigFixtureEndpoints()[:1], opts); err == nil || body != "" {
		t.Fatal("unsupported active rule emitted a partial config")
	}
	if body, err := render.BuildXrayJSON(nil, opts); err == nil || body != "" {
		t.Fatal("empty single config skipped its active rules")
	}
	opts.Frame, _ = render.ParseConfigFrame("singbox", "{}")
	if body, err := render.BuildXrayJSONArray(nil, opts); err == nil || body != "" {
		t.Fatal("mismatched frame accepted")
	}
}

func TestXrayArrayLimitsRepeatedFrameOutput(t *testing.T) {
	body := `{"label":"` + strings.Repeat("A", 240<<10) + `"}`
	frame, err := render.ParseConfigFrame("xrayjson-array", body)
	if err != nil {
		t.Fatal(err)
	}
	peers := make([]render.ConfigEndpoint, 150)
	for i := range peers {
		peers[i] = render.ConfigEndpoint{Protocol: "xray", Subprotocol: "socks"}
	}
	text, err := render.BuildXrayJSONArray(peers, render.ConfigOptions{Frame: frame})
	if err == nil || text != "" {
		t.Fatal("oversized frame expansion returned a partial subscription")
	}
}

func TestXraySplitDNSPreservesLiteralFields(t *testing.T) {
	root := `{"10":"ten","2":"two","__proto__":"metadata","dns-label":"a","iceslab":{"routing":"preset"}}`
	f, err := render.ParseConfigFrame("xrayjson", root)
	if err != nil {
		t.Fatal(err)
	}
	opts := render.ConfigOptions{Frame: f, RoutingPreset: "proxy-all"}
	text, err := render.BuildXrayJSON(nil, opts)
	if err != nil || !strings.Contains(text, `"__proto__": "metadata"`) {
		t.Fatal("ordinary JSON property lost", err)
	}
	opts.RoutingPreset = "cn-split"
	text, err = render.BuildXrayJSON(nil, opts)
	two, ten := strings.Index(text, `"2":`), strings.Index(text, `"10":`)
	dns, label := strings.Index(text, `"dns":`), strings.Index(text, `"dns-label":`)
	if err != nil || strings.Contains(text, `"__proto__"`) || two < 0 || two >= ten || ten >= dns || dns >= label {
		t.Fatal("split DNS insertion order", err)
	}
}
