package mirror_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestPageEndpointsScopesFormatsAndProxies(t *testing.T) {
	s := clientFilesFixture()
	s.Squads[0].HostGrant.HostIDs = []string{}
	s.Squads[0].HostGrant.ProfileIDs = []string{"mt", "ss", "proxy"}
	s.DirectSettings.PerNode = true
	s.Users[0].SquadIDs = []string{"one"}
	s.Users[0].Username = "fixture-user"
	base := s.DirectHosts[0]
	s.DirectHosts = nil
	extra := func(id, label, kind string) snapshot.DirectHost {
		h := base
		h.ID, h.BindingID, h.NodeID, h.Kind = id, id, id, "unsupported"
		h.Link.Name, h.ProfileID = label, "proxy"
		h.Extra = &render.ClientLinkOptions{Kind: kind}
		return h
	}
	ss := func(id, label, method string) snapshot.DirectHost {
		h := extra(id, label, "")
		h.Extra, h.ProfileID = nil, "ss"
		h.Shadowsocks = &render.ShadowsocksOptions{Method: method}
		return h
	}
	mt := extra("mtproto", "Telegram", "mtproto")
	mt.Extra.Domain, mt.ProfileID = "fixture.test", "mt"
	socks, http := extra("socks", "SOCKS", "socks"), extra("http", "HTTP", "http")
	socks.NodeID, http.NodeID = "same-proxy-node", "same-proxy-node"
	socks.RegionCode, http.RegionCode = "NL", "NL"
	legacy := ss("legacy", "Outline #1", "aes-256-gcm")
	legacy.RawDisabled = true // Outline has its own independent gate.
	modern := ss("modern", "Modern 2022", "2022-blake3-aes-128-gcm")
	hidden := extra("hidden", "fixture-hidden", "http")
	hidden.Hidden = true
	private := extra("private", "fixture-private", "socks")
	private.ProfileID = "ungranted-profile"
	blocked := ss("blocked", "fixture-outline-disabled", "aes-256-gcm")
	full := *blocked.Full
	full.ClientFormatBlocks = new([]string{"outline"})
	blocked.Full = &full
	s.DirectHosts = []snapshot.DirectHost{mt, legacy, socks, http, modern, hidden, private, blocked}

	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	const link = "https://sub.fixture.test/sub/synthetic?protocols=shadowsocks"
	read := func(req mirror.ClientRequest, url string) subpage.Endpoints {
		t.Helper()
		p, err := m.Prepare(testToken, req)
		if err != nil {
			t.Fatal(err)
		}
		page, err := p.PageEndpoints(at, url)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	all := read(mirror.ClientRequest{Format: "raw"}, link)
	if !slices.Equal(all.Protocols, []string{"mtproto", "shadowsocks", "xray"}) ||
		!slices.Equal(all.ProtocolSwitch.Available, []string{"xray", "shadowsocks", "mtproto"}) ||
		all.ProtocolSwitch.Selected == nil || len(all.ProtocolSwitch.Selected) != 0 {
		t.Fatalf("wrong endpoint order or protocol switch: protocols=%v available=%v selected=%v",
			all.Protocols, all.ProtocolSwitch.Available, all.ProtocolSwitch.Selected)
	}
	if len(all.MTProtoNodes) != 1 || !strings.HasPrefix(all.MTProtoNodes[0].URI, "tg://proxy?") ||
		all.MTProtoNodes[0].TmeURI != "https://t.me/proxy?"+strings.TrimPrefix(all.MTProtoNodes[0].URI, "tg://proxy?") {
		t.Fatal("wrong MTProto buttons")
	}
	if len(all.TelegramProxies) != 2 || all.TelegramProxies[0].Kind != "socks" ||
		all.TelegramProxies[0].TgURI != render.TelegramSocksURI(socks.Link.Host, socks.Link.Port, s.Users[0].Username, s.Users[0].Credentials.XrayUUID) ||
		all.TelegramProxies[0].Username != "fixture-user" || all.TelegramProxies[1].Kind != "http" ||
		all.TelegramProxies[1].TgURI != "" || all.TelegramProxies[1].Password != s.Users[0].Credentials.XrayUUID {
		t.Fatal("wrong Telegram rows or credentials")
	}
	if len(all.OutlineNodes) != 1 || !strings.HasPrefix(all.OutlineNodes[0].Key,
		"ssconf://sub.fixture.test/sub/synthetic?protocols=shadowsocks&format=outline&node=") ||
		!strings.HasSuffix(all.OutlineNodes[0].Key, "#Outline%20%231") {
		t.Fatal("Outline gate, URL or label mismatch")
	}
	b, err := json.Marshal(all)
	if err != nil || strings.Contains(string(b), "fixture-hidden") || strings.Contains(string(b), "fixture-private") ||
		strings.Contains(string(b), "fixture-outline-disabled") {
		t.Fatal("ungranted or hidden client material appeared on the page")
	}
	ranked := read(mirror.ClientRequest{Format: "raw", TopN: 1, ClientCountry: "NL"}, link)
	if !slices.Equal(ranked.Protocols, []string{"xray"}) || len(ranked.TelegramProxies) != 2 || len(ranked.MTProtoNodes) != 0 {
		t.Fatal("topN did not affect the page before its format gates, or per-node links collapsed Telegram")
	}
	mtOnly := read(mirror.ClientRequest{Format: "raw", Protocols: []string{"mtproto"}}, link)
	if !slices.Equal(mtOnly.CarriedFormats, []string{"plain", "raw", "json"}) ||
		!slices.Equal(mtOnly.ProtocolSwitch.Selected, []string{"mtproto"}) ||
		len(mtOnly.ProtocolSwitch.Available) != 3 || len(mtOnly.OutlineNodes) != 0 || len(mtOnly.TelegramProxies) != 0 {
		t.Fatal("post-narrowing capabilities or proxy rows leaked")
	}
	ssOnlyHTTP := read(mirror.ClientRequest{Format: "raw", Protocols: []string{"shadowsocks"}}, "http://sub.fixture.test/sub/synthetic")
	if !slices.Contains(ssOnlyHTTP.CarriedFormats, "outline") || len(ssOnlyHTTP.OutlineNodes) != 0 {
		t.Fatal("Outline capability and HTTPS-only dynamic key were confused")
	}
	s.DirectHosts[0].RawDisabled = true
	installConfigSnapshot(t, m, s)
	mtOnly = read(mirror.ClientRequest{Format: "raw", Protocols: []string{"mtproto"}}, link)
	if !slices.Equal(mtOnly.CarriedFormats, []string{"plain", "json"}) || len(mtOnly.MTProtoNodes) != 0 {
		t.Fatal("page bypassed the selected format's host block")
	}

	s.Users[0].SquadIDs = nil
	installConfigSnapshot(t, m, s)
	empty := read(mirror.ClientRequest{Format: "raw"}, link)
	raw, err := json.Marshal(empty)
	const wantEmpty = `{"protocols":[],"protocolSwitch":{"available":[],"selected":[]},"carriedFormats":[]}`
	if err != nil || string(raw) != wantEmpty {
		t.Fatal("empty access did not produce the empty public shape")
	}
}

func TestPageEndpointsAWGPayloadsAndMissingMaterial(t *testing.T) {
	s := clientFilesFixture()
	u := &s.Users[0]
	u.Credentials.AmneziawgPrivateKey = "fixture-client-key"
	h := &s.DirectHosts[0]
	h.Kind = "unsupported"
	h.Extra = &render.ClientLinkOptions{Kind: "amneziawg"}
	h.AWG = &render.AWGProfile{
		ServerPublicKey: "fixture-server-public",
		Obfuscation:     json.RawMessage(`{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":10,"h2":11,"h3":12,"h4":13}`),
	}
	h3 := *h
	h3.ID, h3.BindingID, h3.Link.Name = "awg3", "binding3", "New generation"
	h3.Extra = &render.ClientLinkOptions{Kind: "amneziawg", AWG3: true}
	h3.AWG = h.AWG.Clone()
	h3.AWG.Geometry3 = json.RawMessage(`{"mtu":1280,"jc":3,"jmin":5,"jmax":7,"s1":20,"s2":21,"s3":22,"s4":23,"h1":"1-2","h2":"3-4","h3":"5-6","h4":"7-8","headerProtectionKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","contentPaddingAddition":"1-3","rekeyAfterTime":"60-90","rekeyTimeout":"3-6","rejectAfterTime":"90-120","keepaliveTimeout":"20-30","maxHandshakeAttempts":"8-10","randomTrailers":true}`)
	s.DirectHosts = append(s.DirectHosts, h3)
	s.Squads[0].HostGrant.HostIDs = []string{h.ID, h3.ID}
	s.AWGPeers = []snapshot.AWGPeer{{UserID: u.ID, ProfileID: h.ProfileID, IP: "10.0.0.2"}}
	m := mirror.New(kernel.FixedClock(at))
	apply := func() { t.Helper(); installConfigSnapshot(t, m, s) }
	page := func(now time.Time) (subpage.Endpoints, error) {
		t.Helper()
		p, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw"})
		if err != nil {
			t.Fatal(err)
		}
		return p.PageEndpoints(now, "https://sub.fixture.test/sub/synthetic")
	}
	apply()
	got, err := page(at)
	if err != nil || len(got.AWGNodes) != 2 || got.AWGNodes[0].AWG3 || !got.AWGNodes[1].AWG3 ||
		!strings.HasSuffix(got.AWGNodes[1].NodeName, " · 3.1") ||
		!slices.Equal(got.CarriedFormats, []string{"json", "wgconf", "amneziavpn"}) {
		t.Fatalf("unexpected AWG capabilities: %v", err)
	}
	for _, node := range got.AWGNodes {
		for _, variant := range []struct{ format, expected string }{{"wgconf", node.Conf}, {"amneziavpn", node.VPNKey}} {
			body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: variant.format, Node: &node.ID})
			if err != nil || body != variant.expected || body == "" {
				t.Fatalf("%s page payload differs from the regular download: %v", variant.format, err)
			}
		}
	}
	s.AWGPeers[0].IP = ""
	apply()
	if result, err := page(at); !errors.Is(err, mirror.ErrConfigUnavailable) || result.CarriedFormats != nil {
		t.Fatal("legacy peer readiness without an address advertised a download")
	}
	s.AWGPeers = nil
	apply()
	if result, err := page(at); !errors.Is(err, mirror.ErrAWGProvisioning) || result.AWGNodes != nil {
		t.Fatal("unprepared peer did not refuse the whole page projection")
	}
	expiry := at
	u.ExpireAt = &expiry
	apply()
	_, err = page(at)
	var refusal *kernel.Refusal
	if !errors.As(err, &refusal) || refusal.Fields["reason"] != "EXPIRED" {
		t.Fatal("expired page projected client data")
	}
	u.ExpireAt, u.RevokedAt = nil, &expiry
	apply()
	_, err = page(at)
	if !errors.As(err, &refusal) || refusal.Fields["reason"] != "REVOKED" {
		t.Fatal("revoked page projected client data")
	}
}
