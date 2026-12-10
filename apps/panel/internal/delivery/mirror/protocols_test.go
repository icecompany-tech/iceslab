package mirror_test

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestProtocolNarrowingBeforePerNodeAndFormatSelection(t *testing.T) {
	s := extendedFixture()
	s.DirectSettings.PerNode = true
	s.DirectSettings.Full.ClientFormats = true
	s.DirectHosts[0].Full.ClientFormatBlocks = &[]string{}
	hy := s.DirectHosts[0]
	hy.ID, hy.BindingID, hy.Kind, hy.ProfileID = "hy", "hy-binding", "unsupported", "hy-profile"
	hy.Hysteria = &render.HysteriaOptions{}
	hy.Link.Host = "hy.example"
	s.Users[0].Credentials.HysteriaPassword = "fixture-hy"
	s.DirectHosts = append(s.DirectHosts, hy)
	for _, sq := range s.Squads {
		sq.HostGrant.HostIDs = []string{"h", "hy"}
		sq.HostGrant.ProfileIDs = []string{"p", "hy-profile"}
	}
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	file := func(req mirror.ClientRequest) string {
		t.Helper()
		b, err := m.RequestBody(testToken, req)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if got := file(mirror.ClientRequest{Format: "raw"}); !strings.HasPrefix(got, "vless://") || !strings.Contains(got, "hy.example") {
		t.Fatal("distinct generated labels must retain both protocols")
	}
	for _, format := range []string{"raw", "plain", "mihomo"} {
		body := file(mirror.ClientRequest{Format: format, Protocols: []string{"hysteria"}})
		if format == "plain" {
			raw, err := base64.StdEncoding.DecodeString(body)
			if err != nil {
				t.Fatal(err)
			}
			body = string(raw)
		}
		if !strings.Contains(body, "hy.example") || strings.Contains(body, "direct.example") {
			t.Fatalf("%s did not retain exactly the selected protocol", format)
		}
	}
	asked := []string{"xray"}
	p, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw", Protocols: asked})
	if err != nil {
		t.Fatal(err)
	}
	asked[0] = "hysteria"
	body, err := p.Render(at)
	if err != nil || !strings.HasPrefix(body, "vless://") {
		t.Fatal("prepared filter changed")
	}
	checkEmpty := func(format string, protocols, available []string, node *string) {
		t.Helper()
		_, err := m.RequestBody(testToken, mirror.ClientRequest{Format: format, Protocols: protocols, Node: node})
		var empty *mirror.ProtocolEmpty
		if !errors.As(err, &empty) || empty.Format != format || !slices.Equal(empty.Protocols, protocols) || !slices.Equal(empty.Available, available) {
			t.Fatalf("%s narrowing = %+v, err=%v", format, empty, err)
		}
	}
	checkEmpty("xrayjson", []string{"hysteria"}, []string{"hysteria", "xray"}, nil)
	name := "absent"
	checkEmpty("wgconf", []string{"xray"}, []string{"hysteria", "xray"}, &name)
	s.DirectHosts[0].Hidden = true
	s.DirectHosts[1].RawDisabled = true
	installConfigSnapshot(t, m, s)
	checkEmpty("raw", []string{"hysteria"}, []string{"hysteria"}, nil)
	if got := file(mirror.ClientRequest{Format: "raw"}); got != "" {
		t.Fatal("legacy empty output changed")
	}
	s.Users[0].SquadIDs = nil
	installConfigSnapshot(t, m, s)
	checkEmpty("raw", []string{"xray"}, []string{}, nil)
}

func TestProtocolNarrowingHiddenTemplateAndNamedServer(t *testing.T) {
	s := extendedFixture()
	p := s.DirectSettings.Full.RequestPolicy
	p.Templates["singbox"] = map[string]snapshot.RequestTemplate{"private": {
		ID: "custom", Type: "singbox", Name: "private",
		Body: `{"iceslab":{"includeHiddenHosts":true},"outbounds":[{"type":"selector","tag":"Auto","outbounds":[]}]}`,
	}}
	s.DirectHosts[0].Hidden = true
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	req := mirror.ClientRequest{Format: "singbox", Template: templateName("private"), Protocols: []string{"xray"}}
	if body, err := m.RequestBody(testToken, req); err != nil || !strings.Contains(body, "direct.example") {
		t.Fatal("the explicit template lost its granted hidden host", err)
	}
	req.Protocols = []string{"hysteria"}
	_, err := m.RequestBody(testToken, req)
	var empty *mirror.ProtocolEmpty
	if !errors.As(err, &empty) || len(empty.Available) != 0 {
		t.Fatal("hidden protocols leaked in the public explanation", err)
	}

	h := &s.DirectHosts[0]
	h.Hidden = false
	h.Kind = "unsupported"
	h.Shadowsocks = &render.ShadowsocksOptions{Method: "aes-256-gcm"}
	h.Full.ClientFormatBlocks = &[]string{}
	s.DirectSettings.Full.ClientFormats = true
	installConfigSnapshot(t, m, s)
	req = mirror.ClientRequest{Format: "outline", Node: templateName("missing"), Protocols: []string{"shadowsocks"}}
	_, err = m.RequestBody(testToken, req)
	if !errors.As(err, &empty) || !slices.Equal(empty.Available, []string{"shadowsocks"}) {
		t.Fatal("expected empty narrowing before unknown-node for a served Outline door", err)
	}
}

func TestProtocolNarrowingBeforeCascadeLineCollapse(t *testing.T) {
	s := cascadeFixture()
	a, b := &s.DirectHosts[0], &s.DirectHosts[1]
	b.Kind, b.CascadeID, b.NodeID = "unsupported", "", a.NodeID
	b.Hysteria = &render.HysteriaOptions{}
	b.Link.Name, b.Link.Port = "DE", 80
	s.Users[0].Credentials.HysteriaPassword = "fixture-hy"
	s.DirectSettings.PerNode = true
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("fixture", s, nil); err != nil {
		t.Fatal(err)
	}
	plain, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "raw"})
	if err != nil || !strings.HasPrefix(plain, "vless://") || strings.Contains(plain, "hysteria2://") {
		t.Fatal("the cascade should win the per-node collapse")
	}
	filtered, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "raw", Protocols: []string{"hysteria"}})
	if err != nil || !strings.HasPrefix(filtered, "hysteria2://") || strings.Contains(filtered, "vless://") {
		t.Fatal("filtering first should preserve the lower-priority Hysteria endpoint")
	}
}

func TestProtocolNarrowingDoesNotTreatUnsupportedTransportAsAnAbsentDoor(t *testing.T) {
	s := extendedFixture()
	network := "unsupported"
	s.DirectHosts[0].Link.Network = &network
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	got, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "xrayjson-array", Protocols: []string{"xray"}})
	if err != nil || got != "[]\n" {
		t.Fatalf("eligible Xray door with unsupported transport: %q %v", got, err)
	}
}
