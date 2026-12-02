package render_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

// The synthetic inputs are the ones used to record templates-default.golden.json
// in panel-backend/src/modules/subscription/formats/__testdata__.
func defaultConfigFixtureEndpoints() []render.ConfigEndpoint {
	const id = "11111111-1111-4111-8111-111111111111"
	xray := func(name, host, subprotocol, net, sec, sni, fp string) render.ConfigEndpoint {
		return render.ConfigEndpoint{Protocol: "xray", Subprotocol: subprotocol, NodeID: "n", Link: render.RealityLink{
			Name: name, Host: host + ".example.com", Port: 443, UUID: id,
			Network: &net, SecurityLayer: sec, SNI: sni, Fingerprint: &fp,
		}}
	}
	peer := func(protocol, name, host, password string) render.ConfigEndpoint {
		return render.ConfigEndpoint{Protocol: protocol, NodeID: "n", Password: password, Link: render.RealityLink{
			Name: name, Host: host + ".example.com", Port: 443,
		}}
	}
	vision := "xtls-rprx-vision"
	de := xray("de-vless", "de", "vless", "raw", "default", "www.example.com", "chrome")
	de.Link.Flow, de.Link.PublicKey, de.Link.ShortID = &vision, "PUB", "ab"
	nl := xray("nl-ws", "nl", "vless", "ws", "tls", "nl.example.com", "firefox")
	nl.Link.Path, nl.Link.HostHeader, nl.Link.ALPN = "/w", "cdn.example.com", []string{"h2", "http/1.1"}
	fi := xray("fi-xhttp", "fi", "vless", "xhttp", "default", "www.example.org", "chrome")
	fi.Link.XHTTPMode, fi.Link.PublicKey, fi.Link.ShortID, fi.Link.Path = "stream-one", "PUB2", "cd", "/x"
	se := xray("se-vmess", "se", "vmess", "ws", "none", "", "")
	se.Link.Path = "/v"
	pl := xray("pl-trojan", "pl", "trojan", "grpc", "tls", "pl.example.com", "chrome")
	pl.Link.ServiceName, pl.Link.AllowInsecure = "svc", true
	cascade := func(label, taggedID string) render.ConfigEndpoint {
		e := xray(label, "cz", "vless", "raw", "default", "www.example.net", "chrome")
		e.RouteLabel = &label
		e.Link.Flow, e.Link.UUID, e.Link.PublicKey, e.Link.ShortID = &vision, taggedID, "PUB3", "ef"
		return e
	}
	hy := peer("hysteria", "hy", "hy", "p w")
	hy.Hysteria = &render.HysteriaOptions{ObfsPassword: "ob", PinSHA256: "aabb"}
	hy.CertPEM, hy.CertServerName = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", "1.2.3.4"
	hy.PortStart, hy.PortEnd, hy.DownMbps = "20000", "30000", json.RawMessage("100")
	ss := peer("shadowsocks", "ss", "ss", "p")
	ss.Method = "chacha20-ietf-poly1305"
	tuic := peer("tuic", "tuic", "tu", "p")
	tuic.Link.UUID, tuic.ServerName, tuic.CongestionControl = id, "www.example.com", "bbr"
	at := peer("anytls", "anytls", "an", "p")
	at.ServerName = "www.example.com"
	st := peer("shadowtls", "stls", "st", "p")
	st.Handshake, st.SSMethod, st.SSPassword = "www.example.com", "2022-blake3-aes-128-gcm", "p"
	mieru := peer("mieru", "mieru", "mi", "p")
	mieru.Username = "u"
	socks := peer("xray", "tg-socks", "tg", "pw")
	socks.Subprotocol, socks.Username = "socks", "bob"
	http := socks
	http.Link.Name, http.Subprotocol = "tg-http", "http"
	return []render.ConfigEndpoint{de, nl, fi, se, pl,
		cascade("stand-cascade → SE", "11111111-1111-0001-8111-111111111111"),
		cascade("stand-cascade → DE", "11111111-1111-0002-8111-111111111111"),
		hy, ss, tuic, at, st, mieru, socks, http,
	}
}

func TestSingboxMatchesBlackholeDefaultGolden(t *testing.T) {
	all := defaultConfigFixtureEndpoints()
	own := []render.DeviceRouteRule{
		{Match: []string{"geosite:google", "example.io"}, Action: "direct"},
		{Match: []string{"10.0.0.0/8", "port:25"}, Action: "block"},
		{Match: []string{"geoip:us"}, Action: "proxy"},
	}
	// SHA-256 of the recorded UTF-8 documents, including their trailing LF.
	for key, want := range map[string]string{
		"all/proxy-all":           "223394302ecf85307a0285c100b88b72ecd6048ef34819772ea6e4a54205d987",
		"all/proxy-all/url-test":  "17dae8a4814823371ade4ac3ed242ae1ce5015562b1d4f8e533640cb4563d71e",
		"all/ru-split":            "2b237a3cd077b9e5032599583c99b43b5297711e12e3857e6d7c06744223c434",
		"all/ru-split/url-test":   "3252af4c9bf46b59470f8d4913adfc1bc6aeba4bea64d2761a9bd7b73c254a52",
		"all/cn-split":            "9bc9c44372d13f723b6c024a7ce3248698701e07ce4813860afec8c04002c2d1",
		"all/cn-split/url-test":   "728bc9e0997adfdec0bd94ef723efb49b3a4d37cd43254c465f06e3d5e449728",
		"all/own":                 "f7dbeabdaaa882bdb3f52af5aa10ab8e0335f99f1b71eba89f9060471dadc151",
		"all/own/url-test":        "28e1ab7fa99343ed5fd7ca8b505433188c09cd4d82499cf7ea681f9ea342bb75",
		"none/proxy-all":          "a6a474f2b65a3157d287e0ef554fd48703b0b234530ea3ebd75a782b2ed6080c",
		"none/proxy-all/url-test": "a6a474f2b65a3157d287e0ef554fd48703b0b234530ea3ebd75a782b2ed6080c",
		"none/ru-split":           "7cd27fdc5a37a8953516c3212fcf81e79094f705e93f142cf969cec21b9670f5",
		"none/ru-split/url-test":  "7cd27fdc5a37a8953516c3212fcf81e79094f705e93f142cf969cec21b9670f5",
		"none/cn-split":           "fc39b0f9042fc660710e4f3efa5ab11faac6c2bcd82dd2f6f16b374564ca71f5",
		"none/cn-split/url-test":  "fc39b0f9042fc660710e4f3efa5ab11faac6c2bcd82dd2f6f16b374564ca71f5",
		"none/own":                "37f2ed079ed4f70ea9d1bad05e667e6b2d80d6d9cb96ed8006be45f638be4a6e",
		"none/own/url-test":       "37f2ed079ed4f70ea9d1bad05e667e6b2d80d6d9cb96ed8006be45f638be4a6e",
		"one/proxy-all":           "730ba1b26494c4447fe6cb6afd3b93fff0b553501e06955039a97b4353fba53a",
		"one/proxy-all/url-test":  "3ce89098d89fca930c317524743bda8c83a1ee6a06b4bd890249bda1b5fd573f",
		"one/ru-split":            "92d68bbc5b0d0d7f920e09b9c0a610d0f28f4560e304b1fb20bfc77d0bb89b2d",
		"one/ru-split/url-test":   "6e7388164ff4fb6756de35685afe76cb941bdd0d2da22ca44e22233b090a2857",
		"one/cn-split":            "5709ceff0153e453501bc2a33a10508bf6985d0e7bddc8ce0c24b89dcd86624a",
		"one/cn-split/url-test":   "46ac985ba6413e8057a1a7e36a576e06162e555c8e92637b4a23e3f356367228",
		"one/own":                 "cbf60fe474dd81f8862d4f8a4edac903141c35b940d12846013192b1868e3f98",
		"one/own/url-test":        "373ae765726abbbdf7b3d43a129f12977731f7701959fbffe61b07028ef37b41",
	} {
		t.Run(key, func(t *testing.T) {
			parts := strings.Split(key, "/")
			endpoints := all
			switch parts[0] {
			case "one":
				endpoints = all[:1]
			case "none":
				endpoints = nil
			}
			opts := render.ConfigOptions{RoutingPreset: parts[1]}
			if parts[1] == "own" {
				opts.OwnPresetRules = own
			}
			if len(parts) == 3 {
				opts.Bundle = parts[2]
			}
			body, err := render.BuildSingbox(endpoints, opts)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256([]byte(body))
			if hex.EncodeToString(digest[:]) != want {
				t.Fatalf("Default bytes differ; got SHA-256 %x", digest)
			}
		})
	}
}

func TestSingboxReservedTagFromSkippedTransport(t *testing.T) {
	e := defaultConfigFixtureEndpoints()[0]
	e.Key = "one"
	unsupported := e
	network := "kcp"
	unsupported.Link.Network = &network
	body, err := render.BuildSingbox([]render.ConfigEndpoint{unsupported, e, e}, render.ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Outbounds []struct {
			Tag, Default string
			Outbounds    []string
		}
	}
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(e.Key))
	base := e.Link.Name + "-xray-" + hex.EncodeToString(hash[:2])
	if len(cfg.Outbounds) != 4 || cfg.Outbounds[0].Tag != base || cfg.Outbounds[1].Tag != base+"-2" ||
		cfg.Outbounds[2].Default != base || strings.Join(cfg.Outbounds[2].Outbounds, ",") != base+","+base+"-2,direct" {
		t.Fatal("selector or tags changed after an unrepresentable predecessor")
	}
}

func TestSingboxLegacyHysteriaValuesAndPin(t *testing.T) {
	e := defaultConfigFixtureEndpoints()[7]
	e.ObfsPassword, e.UpMbps, e.DownMbps = json.RawMessage("true"), json.RawMessage(`"85"`), json.RawMessage("10")
	e.CertPEM = "  CERT A\r\nCERT B\r\n"
	body, err := render.BuildSingbox([]render.ConfigEndpoint{e}, render.ConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Outbounds []struct {
			Obfs struct{ Password json.RawMessage }
			Up   json.RawMessage `json:"up_mbps"`
			Down json.RawMessage `json:"down_mbps"`
			TLS  struct{ Certificate []string }
		}
	}
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Outbounds) == 0 {
		t.Fatal("missing hysteria2 outbound")
	}
	hy := cfg.Outbounds[0]
	if string(hy.Obfs.Password) != "true" || string(hy.Up) != `"85"` || string(hy.Down) != "10" ||
		strings.Join(hy.TLS.Certificate, "|") != "CERT A|CERT B" {
		t.Fatal("incorrect legacy values or certificate lines")
	}
	e.CertPEM = ""
	if body, err := render.BuildSingbox([]render.ConfigEndpoint{e}, render.ConfigOptions{}); err == nil || body != "" {
		t.Fatal("missing trust anchor must not produce a document")
	}
}

func TestSingboxOwnRuleGroups(t *testing.T) {
	rules := []render.DeviceRouteRule{
		{Action: "block", Match: []string{"geosite:ADS", "geosite:ads", "keyword:track"}},
		{Action: "direct", Match: []string{"domain:local.test", "full:www.example.org", "regexp:^x$", "example.io"}},
		{Action: "direct", Match: []string{"geoip:private", "geoip:US", "192.0.2.1", "2001:db8::1", "10.2.0.0/16"}},
		{Action: "block", Match: []string{"port:25", "port:6881-6889"}},
		{Action: "proxy", Match: []string{"geoip:us"}},
	}
	body, err := render.BuildSingbox(defaultConfigFixtureEndpoints()[:1], render.ConfigOptions{OwnPresetRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Route struct {
			Rules []json.RawMessage
			Sets  []struct{ Tag string } `json:"rule_set"`
		}
	}
	if err := json.Unmarshal([]byte(body), &cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"rule_set":["geosite-ads"],"action":"reject"}`,
		`{"domain_keyword":["track"],"action":"reject"}`,
		`{"ip_is_private":true,"action":"route","outbound":"direct"}`,
		`{"rule_set":["geoip-us"],"action":"route","outbound":"direct"}`,
		`{"domain":["www.example.org"],"domain_suffix":["local.test","example.io"],"domain_regex":["^x$"],"action":"route","outbound":"direct"}`,
		`{"ip_cidr":["192.0.2.1/32","2001:db8::1/128","10.2.0.0/16"],"action":"route","outbound":"direct"}`,
		`{"port":[25],"action":"reject"}`,
		`{"port_range":["6881:6889"],"action":"reject"}`,
		`{"rule_set":["geoip-us"],"action":"route","outbound":"Auto"}`,
	}
	if len(cfg.Route.Rules) != len(want) || len(cfg.Route.Sets) != 2 || cfg.Route.Sets[0].Tag != "geosite-ads" || cfg.Route.Sets[1].Tag != "geoip-us" {
		t.Fatal("route rule or remote set ordering changed")
	}
	for i, rule := range cfg.Route.Rules {
		got, err := json.Marshal(rule)
		if err != nil || string(got) != want[i] {
			t.Errorf("rule %d: %s, want %s", i, got, want[i])
		}
	}
}
