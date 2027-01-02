package mirror_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func fullConfigFixture() snapshot.Snapshot {
	s := directFixture()
	s.Format, s.BuiltAt = snapshot.FormatVersion, at
	h := &s.DirectHosts[0]
	h.BindingID, h.NodeID = "binding", "node"
	h.Full = &snapshot.FullHostOptions{}
	s.DirectSettings = &snapshot.DirectSettings{Full: &snapshot.FullSettings{RoutingPreset: "proxy-all"}}
	return s
}

func installConfigSnapshot(t *testing.T, m *mirror.Mirror, s snapshot.Snapshot) {
	t.Helper()
	blob, err := snapshot.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := snapshot.Decode(bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Apply("test", decoded, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFullConfigurationUsesFormatGatesAndLatestGrants(t *testing.T) {
	s := fullConfigFixture()
	m := mirror.New(kernel.FixedClock(at))
	inspect := func(format string, containsHost bool) string {
		t.Helper()
		body, err := m.DirectBody(testToken, format)
		if err != nil || body == "" || strings.Contains(body, "direct.example") != containsHost {
			t.Fatalf("%s configuration: host=%t, err=%v", format, containsHost, err)
		}
		return body
	}
	installConfigSnapshot(t, m, s)
	inspect("singbox", true)
	if inspect("mihomo", true) != inspect("clash", true) {
		t.Fatal("Mihomo alias differs")
	}
	s.DirectHosts[0].Full.MihomoDisabled = true
	s.Users[0].SquadIDs = []string{"two"}
	installConfigSnapshot(t, m, s)
	inspect("singbox", true)
	inspect("clash", false)
	s.Squads[1].HostGrant.ProfileIDs = []string{}
	installConfigSnapshot(t, m, s)
	inspect("singbox", false)
	inspect("mihomo", false)
}

func TestFullConfigurationOwnPresetAndFrameGuards(t *testing.T) {
	s := fullConfigFixture()
	m := mirror.New(kernel.FixedClock(at))
	own := "operator"
	s.Squads[0].CustomRoutingPresetID = &own
	f := s.DirectSettings.Full
	f.OwnPresets = map[string][]render.DeviceRouteRule{own: {{Match: []string{"domain:example.org"}, Action: "direct"}}}
	installConfigSnapshot(t, m, s)
	check := func(format string, wantErr error, needle string) {
		t.Helper()
		body, err := m.DirectBody(testToken, format)
		if !errors.Is(err, wantErr) || !strings.Contains(body, needle) || err != nil && body != "" {
			t.Fatalf("%s: unexpected result, err=%v", format, err)
		}
	}
	check("singbox", nil, "example.org")
	check("mihomo", nil, "example.org")
	other := "cn-split"
	s.Squads[1].RoutingPreset = &other
	delete(f.OwnPresets, own)
	installConfigSnapshot(t, m, s)
	check("singbox", nil, "tun-in") // conflicting squads use the global preset.
	s.Users[0].CustomRoutingPresetID = &own
	installConfigSnapshot(t, m, s)
	check("singbox", mirror.ErrConfigUnavailable, "")
	f.OwnPresets[own] = []render.DeviceRouteRule{}
	f.MihomoDefaultOverride = true
	installConfigSnapshot(t, m, s)
	check("mihomo", mirror.ErrTemplateOverride, "")
	check("clash", mirror.ErrTemplateOverride, "")
	check("singbox", nil, "tun-in")
	s.DirectSettings.Full = nil
	installConfigSnapshot(t, m, s)
	check("singbox", mirror.ErrConfigUnavailable, "")
	check("raw", nil, "direct.example")
}

func TestShadowTLSCanBeSelectedWithoutAShareLink(t *testing.T) {
	s := fullConfigFixture()
	h := &s.DirectHosts[0]
	h.Kind = "unsupported"
	h.Extra = &render.ClientLinkOptions{Kind: "shadowtls"}
	h.Full.ShadowTLS = &snapshot.ShadowTLSOptions{Handshake: "cdn.example", Method: "aes-256-gcm", Password: "synthetic-inner-key"}
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	if raw, err := m.DirectBody(testToken, "raw"); err != nil || raw != "" {
		t.Fatal("unexpected share URI")
	}
	for _, format := range []string{"singbox", "mihomo"} {
		body, err := m.DirectBody(testToken, format)
		if err != nil || !strings.Contains(body, "cdn.example") || !strings.Contains(body, render.DerivedPassword(s.Users[0].Credentials.XrayUUID, "shadowtls")) {
			t.Fatalf("%s missing ShadowTLS transport: %v", format, err)
		}
	}
}
