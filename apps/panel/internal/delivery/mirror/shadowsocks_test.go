package mirror_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestPublishedShadowsocksRotationsAndGrants(t *testing.T) {
	s := directFixture()
	h := &s.DirectHosts[0]
	h.Kind = "unsupported"
	h.Shadowsocks = &render.ShadowsocksOptions{Method: "2022-blake3-aes-128-gcm", ServerPSK: "demo"}
	m := mirror.New(kernel.FixedClock(at))
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return s, nil }, kernel.FixedClock(at))
	apply := func() {
		t.Helper()
		changed, err := p.Rebuild(context.Background())
		if err != nil || !changed {
			t.Fatalf("publication: changed=%v err=%v", changed, err)
		}
		build := p.Current()
		decoded, err := snapshot.Decode(bytes.NewReader(build.Body))
		if err != nil || decoded.DirectHosts[0].Kind != "unsupported" {
			t.Fatal("wire projection lost its v1 marker")
		}
		if err := m.Apply(build.Fingerprint, decoded, nil); err != nil {
			t.Fatal(err)
		}
	}
	body := func(format string) string {
		t.Helper()
		got, err := m.DirectBody(testToken, format)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	apply()
	const first = "ss://MjAyMi1ibGFrZTMtYWVzLTEyOC1nY206ZGVtbzpGdmp3RWVOOFpXcGUwcHN0YXYxQ0lBPT0@direct.example:443#Fixture"
	if body("raw") != first || body("plain") != base64.StdEncoding.EncodeToString([]byte(first)) {
		t.Fatal("published SS2022 bytes differ")
	}
	h.Shadowsocks.ServerPSK = "rotated"
	apply()
	second := body("raw")
	if second == first || !strings.HasPrefix(second, "ss://") {
		t.Fatal("server key rotation not applied")
	}
	s.Users[0].Credentials.XrayUUID = "00000000-0000-4000-8000-000000000002"
	apply()
	third := body("raw")
	if third == second || !strings.HasPrefix(third, "ss://") {
		t.Fatal("user key rotation not applied")
	}
	s.Users[0].SquadIDs = []string{"two"}
	h.PlainDisabled = true
	apply()
	if body("raw") != third || body("plain") != "" {
		t.Fatal("independent grant or format lost")
	}
	s.Users[0].SquadIDs = nil
	apply()
	if body("raw") != "" {
		t.Fatal("revoked host still issued")
	}
	s.Users[0].SquadIDs = []string{"one"}
	h.Shadowsocks = nil // snapshot from a previous producer
	apply()
	if _, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrDirectUnsupported) {
		t.Fatalf("old projection: %v", err)
	}
}

func TestShadowsocksBindingOnXrayEntry(t *testing.T) {
	s := cascadeFixture()
	x, ss := &s.DirectHosts[0], &s.DirectHosts[1]
	ss.Kind, ss.CascadeID, ss.NodeID = "unsupported", "", x.NodeID
	ss.Shadowsocks = &render.ShadowsocksOptions{Method: "aes-128-gcm"}
	ss.Link.Name, ss.Link.Port = "DE", 80
	m := mirror.New(kernel.FixedClock(at))
	read := func(format string) string {
		t.Helper()
		if err := m.Apply("fixture", s, nil); err != nil {
			t.Fatal(err)
		}
		out, err := m.DirectBody(testToken, format)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	full := read("raw")
	if strings.Count(full, "\n") != 5 || !strings.Contains(full, "\nss://") || !strings.Contains(full, "-ffff-") {
		t.Fatal("mixed entry lost its plain SS or cascade grant")
	}
	hasSS := func(body string) bool { return strings.HasPrefix(body, "ss://") || strings.Contains(body, "\nss://") }
	ss.Hidden = true
	if out := read("raw"); hasSS(out) || !strings.Contains(out, "-ffff-") {
		t.Fatal("hidden SS must continue to contribute its squad")
	}
	ss.Hidden = false
	s.DirectSettings.PerNode = true
	if out := read("raw"); hasSS(out) || strings.Count(out, "\n") != 4 {
		t.Fatal("lower SS port displaced Xray")
	}
	x.RawDisabled = true
	if read("raw") != "" || read("plain") == "" {
		t.Fatal("wrong winner after a format was disabled")
	}
	s.Users[0].Credentials.XrayUUID = ""
	if read("plain") != "" {
		t.Fatal("missing UUID still produced SS or Xray")
	}
}
