package render_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func vmessBody(t *testing.T, link string) []byte {
	t.Helper()
	data, ok := strings.CutPrefix(link, "vmess://")
	if !ok || strings.Contains(link, "#") {
		t.Fatal("VMess name must be inside the payload")
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestVMessPayloadWithFinalName(t *testing.T) {
	network, fp, mode := "xhttp", "chrome", "stream-up"
	link := render.RealityLink{
		UUID: "test-id", Host: "[2001:db8::1]", Port: 443, Name: "узел №2 <&>\u2028新\u2029 \\u2028",
		Network: &network, Path: "/edge", HostHeader: "cdn.example", SecurityLayer: "tls",
		SNI: "tls.example", Fingerprint: &fp, ALPN: []string{"h2", "http/1.1"},
		AllowInsecure: true, PublicKey: "unused", ShortID: "unused",
	}
	// This is the exact field order of JSON.stringify in buildVmessUri,
	// including fp before alpn and both actual separators and literal escapes.
	want := `{"v":"2","ps":"узел №2 <&>` + "\u2028新\u2029" + ` \\u2028","add":"[2001:db8::1]","port":"443","id":"test-id","aid":"0","scy":"auto","net":"xhttp","type":"stream-up","host":"cdn.example","path":"/edge","tls":"tls","sni":"tls.example","fp":"chrome","alpn":"h2,http/1.1"}`
	if string(vmessBody(t, render.VMessLink(link, &mode))) != want {
		t.Fatal("VMess JSON differs from the expected v2rayN payload")
	}
}

func TestVMessStoredTransportsAndEmptyModes(t *testing.T) {
	empty := ""
	for _, tc := range []struct {
		network, net, header, host, path string
		mode                             *string
	}{
		{"raw", "tcp", "none", "", "", nil},
		{"tcp", "tcp", "none", "", "", nil},
		{"", "", "none", "", "", nil},
		{"xhttp-mode", "xhttp-mode", "none", "", "", nil},
		{"xhttp", "xhttp", "auto", "front.example", "/path", nil},
		{"xhttp", "xhttp", "", "front.example", "/path", &empty},
		{"ws", "ws", "none", "front.example", "/path", nil},
		{"httpupgrade", "httpupgrade", "none", "front.example", "/path", nil},
		{"grpc", "grpc", "none", "", "service", nil},
		{"kcp", "kcp", "none", "", "", nil},
	} {
		link := render.RealityLink{
			UUID: "test-id", Network: &tc.network, HostHeader: "front.example", Path: "/path",
			ServiceName: "service", SecurityLayer: "default", SNI: "unused.example", ALPN: []string{"h2"},
		}
		var fields map[string]string
		if err := json.Unmarshal(vmessBody(t, render.VMessLink(link, tc.mode)), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["net"] != tc.net || fields["type"] != tc.header || fields["host"] != tc.host ||
			fields["path"] != tc.path || fields["tls"] != "" || len(fields) != 12 {
			t.Errorf("unexpected legacy VMess fields for network %q, mode %v", tc.network, tc.mode)
		}
	}
	link := render.RealityLink{UUID: "test-id", SecurityLayer: "tls", ALPN: []string{""}}
	var fields map[string]string
	if err := json.Unmarshal(vmessBody(t, render.VMessLink(link, nil)), &fields); err != nil {
		t.Fatal(err)
	}
	if alpn, ok := fields["alpn"]; !ok || alpn != "" || fields["net"] != "tcp" {
		t.Error("nil network / explicit empty ALPN entry not preserved")
	}
	unknown := "future"
	link.Network = &unknown
	if render.VMessLink(link, nil) != "" || render.VMessLink(render.RealityLink{}, nil) != "" {
		t.Error("unsupported network or absent UUID produced a share link")
	}
}

func TestPlainProxyLinksRawAndBase64List(t *testing.T) {
	socks := render.PlainProxyLink("socks", "u", "pw", "s.example", 1080, "SOCKS")
	http := render.PlainProxyLink("http", "u@", "p:#", "[2001:db8::1]", 3128, "A #2")
	const first = "socks://dTpwdw==@s.example:1080#SOCKS"
	const second = "http://u%40:p%3A%23@[2001:db8::1]:3128#A%20%232"
	if socks != first || http != second {
		t.Fatal("unexpected proxy link encoding")
	}
	if render.WithRemark(socks, "B 2") != "socks://dTpwdw==@s.example:1080#B%202" ||
		render.WithRemark(http, "") != "http://u%40:p%3A%23@[2001:db8::1]:3128#" {
		t.Error("renaming a client link changed the dial parameters")
	}
	if got := render.PlainList([]string{socks, "", http}); got != base64.StdEncoding.EncodeToString([]byte(first+"\n"+second)) {
		t.Error("plain should contain the two raw client URIs")
	}
	if render.PlainProxyLink("socks", "", "", "s.example", 1080, "") != "" ||
		render.PlainProxyLink("other", "u", "pw", "s.example", 1080, "") != "" {
		t.Error("missing credential or unsupported kind produced a link")
	}
	if render.PlainProxyLink("http", "", "pw", "s.example", 80, "") != "http://:pw@s.example:80#" {
		t.Error("a legacy empty username must be preserved")
	}
}
