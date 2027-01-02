package mirror_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

const testToken = "synthetic-subscription"
const wantRaw = "vless://10000000-0000-4000-8000-000000000001@direct.example:443?type=raw&security=none&encryption=none&flow=xtls-rprx-vision#Fixture"

func directFixture() snapshot.Snapshot {
	u := anna()
	u.TokenSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(testToken)))
	u.Credentials.XrayUUID = "10000000-0000-4000-8000-000000000001"
	u.SquadIDs = []string{"one", "two"}
	grants := func(id string) contract.SquadRecord {
		return contract.SquadRecord{ID: id, HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"p"}, HostIDs: []string{"h"}}}
	}
	return snapshot.Snapshot{Users: []contract.UserRecord{u}, Squads: []contract.SquadRecord{grants("one"), grants("two")},
		DirectHosts: []snapshot.DirectHost{{ID: "h", ProfileID: "p", Kind: "vless", Link: render.RealityLink{Host: "direct.example", Port: 443, Name: "Fixture", SecurityLayer: "none"}}}}
}

func TestPublishedGrantAndRevocationChangeTheClientBody(t *testing.T) {
	ctx := context.Background()
	current := directFixture()
	clock := kernel.FixedClock(at)
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return current, nil }, clock)
	m := mirror.New(clock)
	apply := func() {
		t.Helper()
		changed, err := p.Rebuild(ctx)
		if err != nil || !changed {
			t.Fatalf("publication: changed=%v err=%v", changed, err)
		}
		build := p.Current()
		decoded, err := snapshot.Decode(bytes.NewReader(build.Body))
		if err != nil {
			t.Fatal(err)
		}
		m.Apply(build.Fingerprint, decoded, nil)
	}
	body := func(want string) {
		t.Helper()
		raw, err := m.DirectBody(testToken, "raw")
		if err != nil || raw != want {
			t.Fatalf("raw body mismatch: %v", err)
		}
		plain, err := m.DirectBody(testToken, "plain")
		if err != nil || plain != base64.StdEncoding.EncodeToString([]byte(want)) {
			t.Fatalf("plain body mismatch: %v", err)
		}
	}
	apply()
	body(wantRaw)
	current.Users[0].SquadIDs = []string{"two"}
	apply()
	body(wantRaw)
	current.Squads[1].HostGrant.ProfileIDs = []string{}
	apply()
	body("")
	current.Users[0].SquadIDs = []string{"one", "two"}
	current.Squads[0].HostGrant.HostIDs = []string{"different-host"}
	apply()
	body("") // one squad grants the profile, the other names the host
	current.Squads[0].HostGrant.HostIDs = []string{}
	apply()
	body(wantRaw) // removing the last narrowing row opens hosts of the profile
	current.DirectHosts[0].Link.Port = 8443
	apply()
	raw, err := m.DirectBody(testToken, "raw")
	if err != nil || raw == wantRaw || raw == "" {
		t.Fatal("updated host did not replace the old link")
	}
}

func TestSubscriptionWaitsForJustCreatedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := mirror.New(kernel.FixedClock(at))
		empty := directFixture()
		empty.Users = nil
		if err := m.Apply("empty", empty, nil); err != nil {
			t.Fatal(err)
		}
		req := mirror.ClientRequest{Format: "raw"}
		done := make(chan error, 1)
		go func() {
			page, err := m.PrepareSubscription(t.Context(), testToken, req)
			if err == nil && page.User.ID != directFixture().Users[0].ID {
				err = errors.New("wrong subscription")
			}
			done <- err
		}()
		synctest.Wait()
		if err := m.Apply("unrelated", empty, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := m.Apply("created", directFixture(), nil); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err := m.PrepareSubscription(t.Context(), "unknown", req)
		var refusal *kernel.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "NOT_FOUND" || time.Since(start) != time.Second {
			t.Fatal("missing subscription did not preserve the bounded 404")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := m.PrepareSubscription(ctx, "unknown", req); !errors.Is(err, context.Canceled) {
			t.Fatal("subscription wait ignored cancellation")
		}
	})
}

func TestSubscriptionWaitLimitDoesNotBlockKnownLinks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := mirror.New(kernel.FixedClock(at))
		if err := m.Apply("current", directFixture(), nil); err != nil {
			t.Fatal(err)
		}
		req := mirror.ClientRequest{Format: "raw"}
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 64)
		for range cap(done) {
			go func() {
				_, err := m.PrepareSubscription(ctx, "missing", req)
				done <- err
			}()
		}
		synctest.Wait()
		_, err := m.PrepareSubscription(t.Context(), "overflow", req)
		var refusal *kernel.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "NOT_FOUND" {
			t.Fatal("overflow must refuse an unknown link")
		}
		if _, err := m.PrepareSubscription(t.Context(), testToken, req); err != nil || !time.Now().Equal(start) {
			t.Fatal("saturated waiters delayed a lookup or blocked a known link")
		}
		cancel()
		for range cap(done) {
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal("missing cancellation")
			}
		}
		_, err = m.PrepareSubscription(t.Context(), "missing", req)
		if !errors.As(err, &refusal) || refusal.Code != "NOT_FOUND" || time.Since(start) != time.Second {
			t.Fatal("wait capacity was not restored")
		}
	})
}

func TestDirectRefusalsAndOldSnapshots(t *testing.T) {
	s := directFixture()
	m := mirror.New(kernel.FixedClock(at))
	m.Apply("first", s, nil)
	if got, err := m.DirectBody("unlisted", "raw"); got != "" || err == nil {
		t.Fatal("unknown token accepted")
	}
	s.Users[0].Status = "disabled"
	s.Users[0].RevokedAt = &at
	m.Apply("revoked", s, nil)
	var refusal *kernel.Refusal
	if got, err := m.DirectBody(testToken, "raw"); got != "" || !errors.As(err, &refusal) || refusal.Fields["reason"] != "REVOKED" {
		t.Fatal("revocation must precede status")
	}
	s = directFixture()
	s.DirectHosts = nil
	m.Apply("older-producer", s, nil)
	if _, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrCatalogUnavailable) {
		t.Fatal("missing catalog mistaken for an empty subscription")
	}
	s = directFixture()
	s.DirectHosts[0].Kind = "unsupported"
	m.Apply("cascade", s, nil)
	if _, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrDirectUnsupported) {
		t.Fatal("unsupported entry emitted a direct link")
	}
}

func TestDirectLinksPreserveLegacyTransportNames(t *testing.T) {
	for _, name := range []string{"", "xhttp-mode"} {
		s := directFixture()
		s.DirectHosts[0].Link.Network = &name
		m := mirror.New(kernel.FixedClock(at))
		m.Apply("fixture", s, nil)
		want := "vless://10000000-0000-4000-8000-000000000001@direct.example:443?type=" + name + "&security=none&encryption=none#Fixture"
		got, err := m.DirectBody(testToken, "raw")
		if got != want || err != nil {
			t.Fatalf("legacy network %q: URI mismatch, %v", name, err)
		}
	}
}

func TestDirectVisibilityAndNodeGrace(t *testing.T) {
	for _, tc := range []struct {
		name, format string
		adjust       func(*snapshot.DirectHost)
		empty        bool
	}{
		{"hidden", "raw", func(h *snapshot.DirectHost) { h.Hidden = true }, true},
		{"raw disabled", "raw", func(h *snapshot.DirectHost) { h.RawDisabled = true }, true},
		{"plain independent", "plain", func(h *snapshot.DirectHost) { h.RawDisabled = true }, false},
		{"unknown transport", "raw", func(h *snapshot.DirectHost) { n := "unknown"; h.Link.Network = &n }, true},
		{"at grace boundary", "raw", func(h *snapshot.DirectHost) { v := at.Add(-90 * time.Second); h.UnreachableSince = &v }, true},
		{"within grace", "raw", func(h *snapshot.DirectHost) { v := at.Add(-89 * time.Second); h.UnreachableSince = &v }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := directFixture()
			tc.adjust(&s.DirectHosts[0])
			m := mirror.New(kernel.FixedClock(at))
			m.Apply("fixture", s, nil)
			got, err := m.DirectBody(testToken, tc.format)
			if err != nil || (got == "") != tc.empty {
				t.Fatalf("unexpected visibility: %v", err)
			}
		})
	}
}
