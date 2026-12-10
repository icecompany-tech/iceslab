package mirror_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestAWGDownloadOnlyIssuesOwnPreparedPeer(t *testing.T) {
	s := directFixture()
	s.DirectSettings = &snapshot.DirectSettings{Full: &snapshot.FullSettings{ClientFormats: true}}
	user := &s.Users[0]
	user.Credentials.AmneziawgPrivateKey = "client-a"
	other := *user
	other.ID = "user-b"
	other.Credentials.AmneziawgPrivateKey = "client-b"
	hash := sha256.Sum256([]byte("token-b"))
	other.TokenSHA256 = hex.EncodeToString(hash[:])
	s.Users = append(s.Users, other)
	h := &s.DirectHosts[0]
	h.BindingID, h.NodeID = "binding", "node"
	h.Kind = "unsupported"
	h.Extra = &render.ClientLinkOptions{Kind: "amneziawg"}
	h.AWG = &render.AWGProfile{ServerPublicKey: "public", Obfuscation: json.RawMessage(`{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":10,"h2":11,"h3":12,"h4":13}`)}
	blocks := []string{}
	h.Full = &snapshot.FullHostOptions{ClientFormatBlocks: &blocks}
	s.AWGPeers = []snapshot.AWGPeer{
		{UserID: s.Users[0].ID, ProfileID: h.ProfileID, IP: "10.0.0.2"},
		{UserID: other.ID, ProfileID: h.ProfileID, IP: "10.0.0.3"},
	}
	m := mirror.New(kernel.FixedClock(at))
	apply := func() { t.Helper(); applyClientLinks(t, m, s) }
	apply()
	key := sha256.Sum256([]byte(h.ID))
	stable := hex.EncodeToString(key[:4])
	for _, node := range []*string{nil, &stable, &h.Link.Name} {
		a, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "wgconf", Node: node})
		if err != nil || !strings.Contains(a, "PrivateKey = client-a\nAddress = 10.0.0.2/32\n") {
			t.Fatal("wrong prepared peer for first subscriber")
		}
		b, err := m.RequestBody("token-b", mirror.ClientRequest{Format: "wgconf", Node: node})
		if err != nil || !strings.Contains(b, "PrivateKey = client-b\nAddress = 10.0.0.3/32\n") {
			t.Fatal("wrong prepared peer for second subscriber")
		}
	}
	s.AWGPeers[0].IP = "" // A v1 readiness record has no client material.
	apply()
	if body, err := m.DirectBody(testToken, "wgconf"); body != "" || !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatal("old readiness record leaked an address")
	}
	if raw, err := m.DirectBody(testToken, "raw"); err != nil || raw != "" {
		t.Fatal("legacy raw listing changed")
	}
	s.AWGPeers = s.AWGPeers[1:]
	apply()
	if body, err := m.DirectBody(testToken, "amneziavpn"); body != "" || !errors.Is(err, mirror.ErrAWGProvisioning) {
		t.Fatal("fresh subscriber received someone else's allocation")
	}
	for _, f := range []string{"wgconf", "amneziavpn"} {
		blocks = []string{f}
		apply()
		if body, err := m.DirectBody("token-b", f); err != nil || body != "" {
			t.Fatal("per-format host prohibition ignored")
		}
	}
	blocks = []string{}
	s.Users[1].SquadIDs = []string{}
	apply()
	if body, err := m.DirectBody("token-b", "wgconf"); err != nil || body != "" {
		t.Fatal("revoked squad still issued a tunnel")
	}
}
