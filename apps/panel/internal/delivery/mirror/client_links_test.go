package mirror_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// Exercise the wire as well as Apply so an omitted field is visible to this test.
func applyClientLinks(t *testing.T, m *mirror.Mirror, s snapshot.Snapshot) {
	t.Helper()
	s.Format, s.BuiltAt = snapshot.FormatVersion, at
	blob, err := snapshot.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	next, err := snapshot.Decode(bytes.NewReader(blob))
	if err := m.Apply("fixture", next, err); err != nil {
		t.Fatal(err)
	}
}

func TestExtraLinksUseIndependentCredentialsAndGrants(t *testing.T) {
	s := directFixture()
	u := &s.Users[0]
	u.Username, u.Credentials.NaivePassword = "Имя A", "synthetic password"
	s.DirectSettings = &snapshot.DirectSettings{}
	base := s.DirectHosts[0]
	s.DirectHosts = nil
	s.Squads[1].HostGrant.HostIDs = []string{"elsewhere"}
	s.Squads[0].HostGrant.HostIDs = []string{}
	for _, kind := range []string{"vmess", "socks", "http", "tuic", "anytls", "mieru", "naive", "mtproto", "shadowtls"} {
		h := base
		h.ID, h.BindingID, h.NodeID, h.Kind, h.Link.Name = kind, kind, "node", "unsupported", kind
		h.Extra = &render.ClientLinkOptions{Kind: kind}
		if kind == "mtproto" {
			h.Extra.Domain = "example.org"
		}
		s.DirectHosts = append(s.DirectHosts, h)
	}
	m := mirror.New(kernel.FixedClock(at))
	body := func(format string) string {
		t.Helper()
		got, err := m.DirectBody(testToken, format)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	applyClientLinks(t, m, s)
	raw := body("raw")
	lines := strings.Split(raw, "\n")
	schemes := []string{"vmess://", "socks://", "http://", "tuic://", "anytls://", "mieru://", "naive+https://", "tg://proxy?"}
	if len(lines) != len(schemes) {
		t.Fatal("wrong number of endpoints")
	}
	for i, scheme := range schemes {
		if !strings.HasPrefix(lines[i], scheme) {
			t.Fatalf("wrong scheme at %d", i)
		}
	}
	if strings.Contains(lines[7], "#") || body("plain") != base64.StdEncoding.EncodeToString([]byte(raw)) {
		t.Fatal("incorrect Telegram or plain body")
	}
	// A hidden, URI-less namesake still changes MTProto's final remark.
	s.DirectHosts[8].Link.Name = "mtproto"
	s.DirectHosts[8].Hidden = true
	applyClientLinks(t, m, s)
	if !strings.HasSuffix(body("raw"), "#mtproto%20%C2%B7%20MTProto") {
		t.Fatal("missing disambiguated Telegram remark")
	}
	u.Credentials.XrayUUID = ""
	applyClientLinks(t, m, s)
	if body("raw") != lines[6]+"\n"+lines[7] {
		t.Fatal("UUID loss removed an independent credential")
	}
	u.Credentials.NaivePassword = ""
	applyClientLinks(t, m, s)
	if body("raw") != lines[7] {
		t.Fatal("shared MTProto endpoint requires an unrelated credential")
	}
	u.SquadIDs = nil
	applyClientLinks(t, m, s)
	if body("raw") != "" || body("plain") != "" {
		t.Fatal("last grant still issued Telegram link")
	}
}

func TestVMessCompetesForCascadeTagsWithoutChangingUUID(t *testing.T) {
	s := cascadeFixture()
	b := &s.DirectHosts[1]
	b.Kind, b.CascadeID = "unsupported", ""
	b.Extra = &render.ClientLinkOptions{Kind: "vmess", EntryCascadeID: "c"}
	s.CascadeRecords = s.CascadeRecords[:2] // one plan, one direction, both entries speak
	m := mirror.New(kernel.FixedClock(at))
	foundVMess, foundVLESS := false, false
	for i := 0; i < 256 && (!foundVMess || !foundVLESS); i++ {
		s.Users[0].ID = fmt.Sprintf("subscriber-%d", i)
		applyClientLinks(t, m, s)
		got, err := m.DirectBody(testToken, "raw")
		if err != nil || got == "" || strings.Contains(got, "\n") {
			t.Fatalf("wrong number of holders: %v", err)
		}
		switch {
		case strings.HasPrefix(got, "vmess://"):
			data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(got, "vmess://"))
			var payload struct{ ID, Ps string }
			if err != nil || json.Unmarshal(data, &payload) != nil || payload.ID != s.Users[0].Credentials.XrayUUID || payload.Ps != b.Link.Name {
				t.Fatal("VMess credential or label retagged")
			}
			foundVMess = true
		case strings.HasPrefix(got, "vless://") && strings.HasSuffix(got, "#DE"):
			foundVLESS = true
		default:
			t.Fatal("unexpected winner")
		}
	}
	if !foundVMess || !foundVLESS {
		t.Fatal("one entry never wins")
	}
}

func TestAbsentNaiveEndpointStillContributesToEntryReach(t *testing.T) {
	s := cascadeFixture()
	b := &s.DirectHosts[1]
	b.Kind, b.CascadeID, b.NodeID = "unsupported", "", s.DirectHosts[0].NodeID
	b.Extra = &render.ClientLinkOptions{Kind: "naive"}
	s.Users[0].Credentials.NaivePassword = ""
	m := mirror.New(kernel.FixedClock(at))
	applyClientLinks(t, m, s)
	out, err := m.DirectBody(testToken, "raw")
	if err != nil || strings.Count(out, "\n") != 4 || !strings.Contains(out, "-ffff-") || strings.Contains(out, "naive+") {
		t.Fatal("missing credential changed the Xray entry grants")
	}
}

func TestAWGReadOnlyPreparationAndRevocation(t *testing.T) {
	s := cascadeFixture()
	s.DirectHosts = s.DirectHosts[:1]
	a := &s.DirectHosts[0]
	a.Kind, a.CascadeID, a.ChainGate = "unsupported", "", "c"
	a.Extra = &render.ClientLinkOptions{Kind: "amneziawg", AWG3: true}
	x := *a
	x.ID, x.BindingID, x.Kind, x.ChainGate, x.Extra = "other", "other-binding", "vless", "", nil
	x.Link.Name = "⚡ Transit → Auto · 3.1"
	s.DirectHosts = append(s.DirectHosts, x)
	s.Squads[0].HostGrant.HostIDs = append(s.Squads[0].HostGrant.HostIDs, "other")
	s.Users[0].Credentials.AmneziawgPrivateKey = "test-only"
	m := mirror.New(kernel.FixedClock(at))
	applyClientLinks(t, m, s)
	if _, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrAWGProvisioning) {
		t.Fatal("uncertain allocation returned success")
	}
	peer := snapshot.AWGPeer{UserID: s.Users[0].ID, ProfileID: x.ProfileID}
	s.AWGPeers = []snapshot.AWGPeer{peer}
	applyClientLinks(t, m, s)
	out, err := m.DirectBody(testToken, "raw")
	if err != nil || !strings.HasPrefix(out, "vless://") || !strings.HasSuffix(out, "%C2%B7%20TCP") {
		t.Fatal("prepared URI-less namesake missing")
	}
	s.DirectHosts[0].Extra.Kind = "awg-pending"
	applyClientLinks(t, m, s)
	if _, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrAWGProvisioning) {
		t.Fatal("missing interface readiness ignored")
	}
	s.CascadeRecords = append(s.CascadeRecords, snapshot.CascadeRecord{Type: "off", CascadeID: "c", SquadID: "one"})
	applyClientLinks(t, m, s)
	out, err = m.DirectBody(testToken, "raw")
	if err != nil || !strings.HasSuffix(out, render.EncodeURIComponent(x.Link.Name)) {
		t.Fatal("disabled chain still needs provisioning or changes label")
	}
}
