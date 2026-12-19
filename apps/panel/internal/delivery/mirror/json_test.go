package mirror

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestPublicJSONExactEmptyAndCompleteness(t *testing.T) {
	used := int64(9007199254740993)
	s := Subscriber{User: contract.UserRecord{ID: "u", ShortID: "s", Username: "a<&", Status: "active", TrafficUsedBytes: &used}, settings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{JSONCatalog: true}}}
	body, err := s.jsonBody(nil, false)
	want := `{"user":{"id":"u","shortId":"s","username":"a<&","status":"active","expireAt":null,"trafficLimitBytes":null,"trafficUsedBytes":9007199254740992},"endpoints":[]}`
	if err != nil || body != want {
		t.Fatalf("unexpected empty JSON: %v", err)
	}
	zero := int64(0)
	s.User.TrafficLimitBytes = &zero
	exp := time.Date(2026, 12, 3, 14, 2, 33, 456900000, time.FixedZone("UTC+3", 10800))
	s.User.ExpireAt = &exp
	body, err = s.jsonBody(nil, false)
	if err != nil || !strings.Contains(body, `"expireAt":"2026-12-03T11:02:33.456Z","trafficLimitBytes":0`) {
		t.Fatal("UTC milliseconds or finite zero lost")
	}
	s.settings.Full.JSONCatalog = false
	if _, err = s.jsonBody(nil, false); !errors.Is(err, ErrConfigUnavailable) {
		t.Fatal("old catalog claimed complete")
	}
	s.settings.Full.JSONCatalog = true
	s.User.TrafficUsedBytes = nil
	if _, err = s.jsonBody(nil, false); !errors.Is(err, ErrConfigUnavailable) {
		t.Fatal("old user synthesized traffic")
	}
}

func TestPublicJSONCascadesAndPublicMetadata(t *testing.T) {
	u := contract.UserRecord{Credentials: contract.Credentials{XrayUUID: "12345678-1234-1234-1234-123456789abc"}}
	s := Subscriber{User: u}
	h := &indexedHost{DirectHost: snapshot.DirectHost{Kind: "cascade-trojan", ID: "host", NodeID: "node", CascadeID: "plan", Remark: "aux", Full: &snapshot.FullHostOptions{ServerDescription: "detail", PublicJSON: json.RawMessage(`{"alpn":[],"allowInsecure":false,"securityLayer":"tls","disableForFormats":["foreign","foreign"],"engine":"xray","path":null}`)}, Link: render.RealityLink{Host: "example.test", Name: "entry", Port: 443, SecurityLayer: "tls"}}}
	h.publicJSON = snapshot.PublicJSONFields(h.Full.PublicJSON)
	row := subscriptionLine{host: h, name: "entry", multiHost: true, exits: []*routeVariant{{tag: 7, label: "exit"}}}
	body, err := s.publicEndpoint(row, true)
	if err != nil || !strings.Contains(string(body), `"hostRemark":"aux","alpn":[],"allowInsecure":false,"securityLayer":"tls","disableForFormats":["foreign","foreign"],"serverDescription":"detail","engine":"xray"`) ||
		!strings.Contains(string(body), `"path":null,"subprotocol":"trojan"`) || !strings.HasSuffix(string(body), `"cascadeExits":[{"label":"exit","tag":7,"cascadeId":"plan"}]}`) {
		t.Fatal("unexpanded Xray endpoint or object order differs")
	}
	h.Kind = "cascade-vless"
	row.name = "exit"
	row.route = row.exits[0]
	row.exits = nil
	body, err = s.publicEndpoint(row, false)
	if err != nil || strings.Contains(string(body), "serverDescription") || strings.Contains(string(body), "cascadeExits") || !strings.Contains(string(body), `"key":"host|route-7"`) || !strings.Contains(string(body), `"uuid":"12345678-1234-0007-1234-123456789abc"`) || !strings.HasSuffix(string(body), `"routeLabel":"exit"}`) {
		t.Fatal("expanded endpoint not identical to tagged route")
	}
}

func TestPublicJSONClientSpecificObjects(t *testing.T) {
	s := Subscriber{User: contract.UserRecord{Username: "a +", Credentials: contract.Credentials{XrayUUID: "u/1", HysteriaPassword: "client-hy", NaivePassword: "client-naive"}}}
	const common = `"alpn":[],"disableForFormats":[],"allowInsecure":false,"securityLayer":"default","engine":"test"`
	cases := []struct {
		kind, props, fragment string
		extra                 *render.ClientLinkOptions
		hy                    *render.HysteriaOptions
		ss                    *render.ShadowsocksOptions
	}{
		{kind: "socks", extra: &render.ClientLinkOptions{Kind: "socks"}, fragment: `"tgUri":"tg://socks?server=example.test&port=443&user=a+%2B&pass=u%2F1"`},
		{kind: "http", extra: &render.ClientLinkOptions{Kind: "http"}, fragment: `"protocol":"xray","subprotocol":"http","nodeName"`},
		{kind: "vmess", extra: &render.ClientLinkOptions{Kind: "vmess"}, props: `,"publicKey":"public-vmess","path":""`, fragment: `"publicKey":"public-vmess","shortId":"","sni":"","flow":"","fingerprint":"","network":"raw","path":"","subprotocol":"vmess","uri":"vmess://`},
		{kind: "hysteria", hy: &render.HysteriaOptions{DownMbps: "5.25"}, props: `,"obfsState":"null","portHoppingStart":1.5,"portHoppingEnd":null`, fragment: `"password":"client-hy","obfsPassword":null,"downMbps":5.25,"portHoppingStart":1.5,"portHoppingEnd":null,"uri":`},
		{kind: "mieru", extra: &render.ClientLinkOptions{Kind: "mieru", MTUText: "1200.25"}, props: `,"mtu":1200.25`, fragment: `"mtu":1200.25,"uri":"mieru://u%2F1@example.test:443?mtu=1200.25&user=a+%2B#entry"`},
		{kind: "naive", extra: &render.ClientLinkOptions{Kind: "naive"}, fragment: `"username":"a +","password":"client-naive","uri":"naive+https://`},
		{kind: "mtproto", extra: &render.ClientLinkOptions{Kind: "mtproto", Domain: "example.test"}, fragment: `"tmeUri":"https://t.me/proxy?server=example.test&port=443&secret=`},
		{kind: "tuic", extra: &render.ClientLinkOptions{Kind: "tuic", ServerName: "example.test", CongestionControl: "bbr"}, fragment: `"serverName":"example.test","congestionControl":"bbr","uri":"tuic://`},
		{kind: "anytls", extra: &render.ClientLinkOptions{Kind: "anytls", ServerName: "example.test"}, fragment: `"serverName":"example.test","uri":"anytls://`},
		{kind: "shadowsocks", ss: &render.ShadowsocksOptions{Method: "aes-256-gcm"}, fragment: `"method":"aes-256-gcm","password":`},
		{kind: "shadowtls", extra: &render.ClientLinkOptions{Kind: "shadowtls"}, fragment: `"handshake":"example.test","ssMethod":"synthetic","ssPassword":"","uri":""`},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			full := &snapshot.FullHostOptions{HysteriaDownMbps: json.RawMessage("5.25"), ShadowTLS: &snapshot.ShadowTLSOptions{Handshake: "example.test", Method: "synthetic"}}
			h := &indexedHost{DirectHost: snapshot.DirectHost{ID: "h", NodeID: "n", BindingID: "b", Full: full, Link: render.RealityLink{Host: "example.test", Port: 443, Name: "entry"}, Extra: tc.extra, Hysteria: tc.hy, Shadowsocks: tc.ss}, publicJSON: snapshot.PublicJSONFields(json.RawMessage("{" + common + tc.props + "}"))}
			got, err := s.publicEndpoint(subscriptionLine{host: h, name: "entry"}, false)
			if err != nil || !strings.Contains(string(got), tc.fragment) {
				t.Fatal("client endpoint DTO differs")
			}
		})
	}
}

func TestPublicJSONSharedSecretsFailClosed(t *testing.T) {
	used := int64(0)
	s := Subscriber{User: contract.UserRecord{TrafficUsedBytes: &used}, settings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{JSONCatalog: true}}}
	full := &snapshot.FullHostOptions{PublicJSON: json.RawMessage(`{"alpn":[],"allowInsecure":false,"disableForFormats":[],"securityLayer":"default","engine":"hysteria","obfsState":"unavailable"}`)}
	h := &indexedHost{DirectHost: snapshot.DirectHost{ID: "h", NodeID: "n", Full: full, Hysteria: &render.HysteriaOptions{}}}
	h.publicJSON = snapshot.PublicJSONFields(h.Full.PublicJSON)
	if body, err := s.jsonBody([]subscriptionLine{{host: h}}, false); body != "" || !errors.Is(err, ErrConfigUnavailable) {
		t.Fatal("partial or shared-credential reply")
	}
	h.Hysteria = nil
	h.Shadowsocks = &render.ShadowsocksOptions{Method: "2022-blake3-aes-128-gcm", ServerPSK: "test-only"}
	if body, err := s.jsonBody([]subscriptionLine{{host: h}}, false); body != "" || !errors.Is(err, ErrConfigUnavailable) {
		t.Fatal("shared PSK reply")
	}
}
