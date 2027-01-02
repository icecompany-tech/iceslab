package mirror_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestDeviceOnlyAWGSubscription(t *testing.T) {
	s := directFixture()
	user := &s.Users[0]
	user.Credentials.AmneziawgPrivateKey = "test-only"
	blocks := []string{}
	for i := range s.DirectHosts {
		s.DirectHosts[i].BindingID = "vless-binding"
		s.DirectHosts[i].NodeID = "vless-node"
		s.DirectHosts[i].Full = &snapshot.FullHostOptions{ClientFormatBlocks: &blocks}
	}
	s.DirectSettings = &snapshot.DirectSettings{Full: &snapshot.FullSettings{ClientFormats: true}}

	awg := snapshot.DirectHost{
		ID: "awg-host", ProfileID: "awg-profile", BindingID: "awg-binding", NodeID: "awg-node", Kind: "unsupported",
		Link:  render.RealityLink{Host: "awg.example", Port: 51820, Name: "AWG device-only", SecurityLayer: "none"},
		Extra: &render.ClientLinkOptions{Kind: "amneziawg"},
		AWG:   &render.AWGProfile{ServerPublicKey: "public", Obfuscation: json.RawMessage(`{"jc":2,"jmin":12,"jmax":35,"s1":99,"s2":76,"s3":0,"s4":0,"h1":10,"h2":11,"h3":12,"h4":13,"i1":"<r 10>","i2":""}`)},
		Full:  &snapshot.FullHostOptions{ClientFormatBlocks: &blocks},
	}
	s.DirectHosts = append(s.DirectHosts, awg)
	s.Squads[0].HostGrant.ProfileIDs = append(s.Squads[0].HostGrant.ProfileIDs, awg.ProfileID)
	s.Squads[0].HostGrant.HostIDs = append(s.Squads[0].HostGrant.HostIDs, awg.ID)

	m := mirror.New(kernel.FixedClock(at))
	apply := func() {
		t.Helper()
		applyClientLinks(t, m, s)
	}
	assertRawVLESS := func() {
		t.Helper()
		raw, err := m.DirectBody(testToken, "raw")
		if err != nil || raw != wantRaw {
			t.Fatalf("device-only marker changed independent VLESS raw: len=%d wantLen=%d err=%v", len(raw), len(wantRaw), err)
		}
	}
	assertProvisioning := func(label string) {
		t.Helper()
		body, err := m.DirectBody(testToken, "raw")
		if body != "" || !errors.Is(err, mirror.ErrAWGProvisioning) {
			t.Fatalf("%s: bodyLen=%d provisioning=%t err=%v", label, len(body), errors.Is(err, mirror.ErrAWGProvisioning), err)
		}
	}

	// A valid device-only grant suppresses the legacy AWG endpoint while the
	// independent VLESS endpoint remains available. No AWG peer is published.
	s.AWGPeers = nil
	s.DeviceOnlyAWG = map[string][]string{user.ID: {awg.ProfileID}}
	apply()
	assertRawVLESS()
	for _, format := range []string{"wgconf", "amneziavpn"} {
		body, err := m.DirectBody(testToken, format)
		if body != "" || err != nil {
			t.Fatalf("device-only AWG leaked through %s: bodyLen=%d err=%v", format, len(body), err)
		}
	}

	// Device-only AWG is first in the node pool, while VLESS is on the second
	// node. Filtering the device-only row must happen before TopN selection.
	s.DirectHosts = []snapshot.DirectHost{awg, s.DirectHosts[0]}
	apply()
	topN, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "raw", TopN: 1})
	if err != nil || topN != wantRaw {
		t.Fatalf("TopN dropped the independent VLESS endpoint: len=%d wantLen=%d err=%v", len(topN), len(wantRaw), err)
	}

	// A marker for another owner, another profile, or no marker at all is not
	// an authorization for this user/profile and must preserve the old refusal.
	for _, tc := range []struct {
		name   string
		marker map[string][]string
	}{
		{name: "foreign owner", marker: map[string][]string{"other-user": {awg.ProfileID}}},
		{name: "foreign profile", marker: map[string][]string{user.ID: {"other-profile"}}},
		{name: "absent marker", marker: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.AWGPeers = nil
			s.DeviceOnlyAWG = tc.marker
			apply()
			assertProvisioning(tc.name)
		})
	}

	// A device-only marker never hides an existing legacy peer. The ordinary
	// peer remains downloadable, and removing only the marker preserves that
	// legacy behavior until the peer itself is removed.
	s.DeviceOnlyAWG = map[string][]string{user.ID: {awg.ProfileID}}
	s.AWGPeers = []snapshot.AWGPeer{{UserID: user.ID, ProfileID: awg.ProfileID, IP: "10.0.0.2"}}
	apply()
	legacy, err := m.DirectBody(testToken, "wgconf")
	containsAddress := strings.Contains(legacy, "Address = 10.0.0.2/32\n")
	if err != nil || !containsAddress {
		t.Fatalf("valid legacy AWG peer was hidden by marker: bodyLen=%d containsAddress=%t err=%v", len(legacy), containsAddress, err)
	}
	assertRawVLESS()

	s.DeviceOnlyAWG = nil
	apply()
	legacy, err = m.DirectBody(testToken, "wgconf")
	containsAddress = strings.Contains(legacy, "Address = 10.0.0.2/32\n")
	if err != nil || !containsAddress {
		t.Fatalf("legacy AWG behavior changed when marker was absent: bodyLen=%d containsAddress=%t err=%v", len(legacy), containsAddress, err)
	}
	s.AWGPeers = nil
	apply()
	assertProvisioning("legacy peer removed")
}
