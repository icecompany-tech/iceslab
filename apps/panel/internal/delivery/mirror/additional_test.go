package mirror_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func clientFilesFixture() snapshot.Snapshot {
	s := fullConfigFixture()
	s.DirectSettings.Full.ClientFormats = true
	blocks := []string{}
	s.DirectHosts[0].Full.ClientFormatBlocks = &blocks
	return s
}

func TestClientFilesRefreshGrantsAndSeparateFormatSwitches(t *testing.T) {
	s := clientFilesFixture()
	m := mirror.New(kernel.FixedClock(at))
	h := &s.DirectHosts[0]
	h.Kind, h.Link.SecurityLayer = "trojan", "tls"
	check := func(format string, containsHost bool) {
		t.Helper()
		body, err := m.DirectBody(testToken, format)
		if err != nil || strings.Contains(body, "direct.example") != containsHost {
			t.Fatalf("%s: expected visible=%t, err=%v", format, containsHost, err)
		}
	}
	formats := []string{"surge", "loon", "quantumultx", "xkeen"}
	installConfigSnapshot(t, m, s)
	for _, f := range formats {
		check(f, true)
	}
	*h.Full.ClientFormatBlocks = []string{"surge"}
	s.Users[0].SquadIDs = []string{"two"}
	installConfigSnapshot(t, m, s)
	for _, f := range formats {
		check(f, f != "surge")
	}
	s.Squads[1].HostGrant.ProfileIDs = nil
	installConfigSnapshot(t, m, s)
	for _, f := range formats {
		check(f, false)
	}
}

func TestOutlineSelectorListsOnlyVisibleAuthorizedServers(t *testing.T) {
	s := clientFilesFixture()
	m := mirror.New(kernel.FixedClock(at))
	h := &s.DirectHosts[0]
	h.Kind, h.Shadowsocks = "unsupported", &render.ShadowsocksOptions{Method: "aes-256-gcm"}
	for i, label := range []string{"Modern", "Hidden", "Disabled", "Private"} {
		row := *h
		row.ID, row.Link.Name = fmt.Sprintf("s%d", i), label
		row.Shadowsocks = &render.ShadowsocksOptions{Method: "2022-blake3-aes-128-gcm"}
		full := *row.Full
		row.Full = &full
		row.Hidden = label == "Hidden"
		if label == "Disabled" {
			blocks := []string{"outline"}
			row.Full.ClientFormatBlocks = &blocks
		}
		if label != "Private" {
			s.Squads[0].HostGrant.HostIDs = append(s.Squads[0].HostGrant.HostIDs, row.ID)
		}
		s.DirectHosts = append(s.DirectHosts, row)
	}
	installConfigSnapshot(t, m, s)
	body, err := m.DirectBody(testToken, "outline")
	if err != nil || !strings.Contains(body, "direct.example") {
		t.Fatalf("default Outline server: %v", err)
	}
	sum := sha256.Sum256([]byte("h"))
	for _, selector := range []string{fmt.Sprintf("%x", sum[:4]), "Fixture"} {
		got, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "outline", Node: &selector})
		if err != nil || got != body {
			t.Fatalf("selecting %q: %v", selector, err)
		}
	}
	for _, selector := range []string{"Modern", "Hidden", "Disabled", "Private", " ", strings.Repeat("🚀", 32)} {
		got, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "outline", Node: &selector})
		var refusal *kernel.Refusal
		if got != "" || !errors.As(err, &refusal) || refusal.Code != "SUBSCRIPTION_NODE_UNKNOWN" {
			t.Fatalf("expected node refusal for %q: %v", selector, err)
		}
		names, _ := refusal.Fields["nodes"].([]string)
		if !slices.Equal(names, []string{"Fixture"}) || refusal.Fields["node"] != selector || strings.Contains(refusal.Message, "cannot carry") != (selector == "Modern") {
			t.Fatalf("incorrect disclosure for %q: %v", selector, refusal)
		}
	}
	for _, selector := range []string{"", strings.Repeat("🚀", 33)} {
		_, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "outline", Node: &selector})
		var refusal *kernel.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "VALIDATION_ERROR" {
			t.Fatalf("expected invalid selector length: %v", err)
		}
	}
}

func TestNamedTunnelOnlyNeedsTheSelectedPeer(t *testing.T) {
	s := clientFilesFixture()
	s.Users[0].Credentials.AmneziawgPrivateKey = "fixture-client"
	a := &s.DirectHosts[0]
	a.Kind = "unsupported"
	a.Extra = &render.ClientLinkOptions{Kind: "amneziawg"}
	a.AWG = &render.AWGProfile{ServerPublicKey: "fixture-public", Obfuscation: json.RawMessage(`{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":6,"h2":7,"h3":8,"h4":9}`)}
	b := *a
	b.ID, b.ProfileID, b.BindingID, b.Link.Name = "b", "p2", "binding2", "Second"
	s.Squads[0].HostGrant.ProfileIDs = append(s.Squads[0].HostGrant.ProfileIDs, b.ProfileID)
	s.Squads[0].HostGrant.HostIDs = append(s.Squads[0].HostGrant.HostIDs, b.ID)
	s.DirectHosts = append(s.DirectHosts, b)
	s.AWGPeers = []snapshot.AWGPeer{{UserID: s.Users[0].ID, ProfileID: a.ProfileID, IP: "10.0.0.2"}}
	m := mirror.New(kernel.FixedClock(at))
	digest := sha256.Sum256([]byte(a.ID))
	id := fmt.Sprintf("%x", digest[:4])
	for _, tc := range []struct {
		kind, name, gate, want string
		generation3            bool
	}{
		{"amneziawg", "Second", "", "Second", false},
		{"awg-pending", a.Link.Name, "", a.Link.Name + " · 3.1", true},
		{"awg-pending", a.Link.Name, "c", "⚡ Transit → Auto · 3.1", true},
	} {
		kind := tc.kind
		s.DirectHosts[1].Extra = &render.ClientLinkOptions{Kind: kind, AWG3: tc.generation3}
		s.DirectHosts[1].Link.Name, s.DirectHosts[1].ChainGate = tc.name, tc.gate
		if tc.gate != "" {
			s.CascadeRecords = cascadeFixture().CascadeRecords
		}
		installConfigSnapshot(t, m, s)
		for _, f := range []string{"wgconf", "amneziavpn"} {
			for _, name := range []string{id, a.Link.Name} {
				body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: f, Node: &name})
				if err != nil || body == "" {
					t.Fatalf("ready tunnel by %q (%s, %s): %v", name, f, kind, err)
				}
			}
			body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: f, Node: &tc.want})
			if body != "" || !errors.Is(err, mirror.ErrAWGProvisioning) {
				t.Fatalf("selected unprepared tunnel (%s, %s): %v", f, kind, err)
			}
		}
	}
}

func TestClientFileFormatGatesAreRequiredInNewSnapshots(t *testing.T) {
	s := clientFilesFixture()
	s.DirectHosts[0].Full.ClientFormatBlocks = nil
	if _, err := snapshot.Encode(s); err == nil {
		t.Fatal("published a new catalog without its host's format gates")
	}
	old := fullConfigFixture()
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, old)
	for _, f := range []string{"surge", "loon", "quantumultx", "xkeen", "outline", "wgconf", "amneziavpn", "json"} {
		body, err := m.DirectBody(testToken, f)
		if body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
			t.Fatalf("%s read an older catalog without format gates: %v", f, err)
		}
	}
}
