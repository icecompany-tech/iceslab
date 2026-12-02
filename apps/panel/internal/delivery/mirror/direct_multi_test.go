package mirror_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestDirectDuplicateLabelsAndLiteralNames(t *testing.T) {
	s := directFixture()
	s.DirectSettings = &snapshot.DirectSettings{}
	s.Squads[0].HostGrant.HostIDs = []string{}
	base := s.DirectHosts[0]
	s.DirectHosts = nil
	var fragments []string
	add := func(key, binding, label, remark string, port int, want string) {
		h := base
		h.ID, h.BindingID, h.NodeID = key, binding, "node"
		h.Link.Name, h.Remark, h.Link.Port = label, remark, port
		s.DirectHosts = append(s.DirectHosts, h)
		fragments = append(fragments, render.EncodeURIComponent(want))
	}
	add("abc", "b1", "Shared", "Default", 443, "Shared · ba78")
	add("foo", "b1", "Shared", "Default", 443, "Shared · 2c26")
	add("bar", "b1", "Shared · ba78", "Default", 443, "Shared · ba78 · fcde")
	add("x", "b2", "Ports", "Default", 443, "Ports · 443")
	add("y", "b3", "Ports", "Default", 8443, "Ports · 8443")
	add("u", "b4", "Alpha", "Alpha", 443, "Alpha · Alpha")
	add("v", "b4", "Other", "Other", 443, "Other")
	add("w", "b5", "Alpha", "Alpha", 443, "Alpha")
	m := mirror.New(kernel.FixedClock(at))
	m.Apply("fixture", s, nil)
	body, err := m.DirectBody(testToken, "raw")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(body, "\n")
	if len(lines) != len(fragments) {
		t.Fatal("unexpected link count")
	}
	for i, uri := range lines {
		_, fragment, ok := strings.Cut(uri, "#")
		if !ok || fragment != fragments[i] {
			t.Fatalf("wrong remark at position %d", i)
		}
	}
}

func TestDirectNodeGraceUsesJavaScriptClockPrecision(t *testing.T) {
	now := at.Truncate(time.Second).Add(800 * time.Microsecond)
	boundary := now.Truncate(time.Millisecond).Add(-90 * time.Second)
	m := mirror.New(kernel.FixedClock(now))
	for _, delta := range []time.Duration{0, 400 * time.Microsecond} {
		s := directFixture()
		since := boundary.Add(delta)
		s.DirectHosts[0].UnreachableSince = &since
		m.Apply("fixture", s, nil)
		got, err := m.DirectBody(testToken, "raw")
		if err != nil || (got != "") != (delta > 0) {
			t.Fatalf("unexpected eligibility at %v: %v", delta, err)
		}
	}
}

// Cross-language ordering vector: for user 100 the TS ranker scores nodes
// 3/2/1 at 117.958/108.818/97.777. User 101 ranks those same nodes 1/2/3.
func TestMultiHostPublication(t *testing.T) {
	s := directFixture()
	id := func(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
	s.Users[0].ID = id(100)
	s.DirectSettings = &snapshot.DirectSettings{}
	base := s.DirectHosts[0]
	host := func(key, profile, binding, name string, node, weight int) snapshot.DirectHost {
		h := base
		h.ID, h.ProfileID, h.BindingID, h.Link.Name = key, profile, binding, name
		h.NodeID, h.Weight = id(node), weight
		return h
	}
	s.DirectHosts = []snapshot.DirectHost{
		host("other", "q", "q1", "Q", 1, 500),
		host("a", "p", "p1", "A", 1, 500),
		host("b", "p", "p2", "Shared", 2, 502),
		host("c", "p", "p3", "Shared", 3, 505),
		host("d", "p", "p3", "D", 3, 505),
	}
	ws := "ws"
	s.DirectHosts[2].Link.Network = &ws
	s.DirectHosts[3].Kind = "trojan"
	for _, sq := range s.Squads {
		sq.HostGrant.ProfileIDs = []string{"p", "q"}
		sq.HostGrant.HostIDs = []string{}
	}
	m := mirror.New(kernel.FixedClock(at))
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return s, nil }, kernel.FixedClock(at))
	publish := func() {
		t.Helper()
		changed, err := p.Rebuild(context.Background())
		if !changed || err != nil {
			t.Fatalf("new revision: %t, %v", changed, err)
		}
		b := p.Current()
		decoded, err := snapshot.Decode(bytes.NewReader(b.Body))
		if err != nil {
			t.Fatal(err)
		}
		m.Apply(b.Fingerprint, decoded, nil)
	}
	check := func(format string, keys ...string) {
		t.Helper()
		var uris []string
		for _, key := range keys {
			for _, h := range s.DirectHosts {
				k, label, override := strings.Cut(key, ":")
				if h.ID != k {
					continue
				}
				link := h.Link
				if override {
					link.Name = label
				}
				if h.Kind == "trojan" {
					link.Password = s.Users[0].Credentials.XrayUUID
					uris = append(uris, render.TrojanLink(link))
				} else {
					link.UUID = s.Users[0].Credentials.XrayUUID
					uris = append(uris, render.VLESSLink(link))
				}
			}
		}
		if len(uris) != len(keys) {
			t.Fatal("invalid expected host")
		}
		want := strings.Join(uris, "\n")
		if format == "plain" {
			want = base64.StdEncoding.EncodeToString([]byte(want))
		}
		got, err := m.DirectBody(testToken, format)
		if got != want || err != nil {
			t.Fatalf("unexpected %s body for %v: %v", format, keys, err)
		}
	}
	publish()
	check("raw", "other", "c:Shared · TCP", "d", "b:Shared · WS", "a")
	s.DirectSettings.PerNode = true
	publish()
	check("plain", "other", "c:Shared · TCP", "d", "b:Shared · WS", "a")
	s.Users[0].ID = id(101)
	publish()
	check("raw", "other", "a", "b:Shared · WS", "c:Shared · TCP", "d")
	s.Users[0].ID = id(100)
	s.DirectHosts[2].Hidden = true
	s.DirectHosts[3].RawDisabled = true
	publish()
	check("raw", "other", "d", "a")
	check("plain", "other", "c:Shared · TCP", "d", "a")
	s.DirectSettings.EntryPoolSize = 1
	s.DirectHosts[4].Hidden = true
	publish()
	check("raw", "other")        // Winning p node has no raw lines. No replacement.
	check("plain", "other", "c") // b is outside the pool so c loses its suffix.
	for i := range s.Squads {
		s.Squads[i].HostGrant.HostIDs = []string{"a", "b"}
		publish()
		if i == 0 {
			check("plain", "other", "c")
		}
	}
	check("plain") // b wins over a; it is still hidden.
	s.DirectHosts[2].Hidden = false
	publish()
	check("raw", "b")
	s.DirectSettings = nil
	publish()
	if got, err := m.DirectBody(testToken, "plain"); got != "" || err != mirror.ErrDirectUnsupported {
		t.Fatal("multi-host result from an older catalog")
	}
}
