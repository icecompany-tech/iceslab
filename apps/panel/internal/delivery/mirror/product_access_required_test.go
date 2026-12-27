package mirror_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestRequireProductAccessColdStart(t *testing.T) {
	clock := kernel.FixedClock(at)
	s := directFixture()
	user, group, profile, binding, node, host, product := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	s.Users[0].ID = user.String()
	s.Users[0].SquadIDs = []string{group.String()}
	s.Squads = s.Squads[:1]
	s.Squads[0].ID = group.String()
	s.Squads[0].HostGrant.ProfileIDs = []string{profile.String()}
	s.Squads[0].HostGrant.HostIDs = []string{host.String()}
	h := &s.DirectHosts[0]
	h.ID, h.ProfileID, h.BindingID, h.NodeID = host.String(), profile.String(), binding.String(), node.String()

	publisher := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return s, nil }, clock)
	if _, err := publisher.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	handler := snapshot.Handler(publisher, time.Millisecond)
	stale := false
	client := &http.Client{Transport: productTestTransport(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		res := rec.Result()
		if stale {
			res.Header.Set(snapshot.CheckedAtHeader, at.Add(-time.Hour).Format(time.RFC3339Nano))
		}
		return res, nil
	})}
	const endpoint = "https://snapshot.fixture.invalid/snapshot"
	legacy := mirror.New(clock)
	if err := mirror.NewPuller(client, endpoint, legacy, nil).Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if raw, err := legacy.DirectBody(testToken, "raw"); err != nil || raw != wantRaw {
		t.Fatalf("default reader failed to serve valid v1: %v", err)
	}

	m := mirror.New(clock)
	m.RequireProductAccess()
	pull := mirror.NewPuller(client, endpoint, m, nil)
	refuse := func() {
		t.Helper()
		if err := pull.Once(t.Context()); !errors.Is(err, snapshot.ErrBroken) {
			t.Fatalf("unexpected cold-start rejection: %v", err)
		}
		if m.Fingerprint() != "" {
			t.Fatal("reader installed a rejected snapshot")
		}
		if raw, err := m.DirectBody(testToken, "raw"); !errors.Is(err, mirror.ErrCatalogUnavailable) || raw != "" {
			t.Fatalf("subscription available before fresh v2: %v", err)
		}
	}
	refuse()
	s.ProductAccess = &productaccess.Policy{
		Bindings:    []productaccess.Binding{{ProductID: product, BindingID: binding, ProfileID: profile, NodeID: node, Active: true, Version: 1}},
		Assignments: []productaccess.Assignment{{ID: uuid.New(), ProductID: product, UserID: user, Version: 1}},
	}
	stale = true
	refuse()
	stale = false
	if err := pull.Once(t.Context()); err != nil {
		t.Fatalf("fresh v2: %v", err)
	}
	if raw, err := m.DirectBody(testToken, "raw"); err != nil || raw != wantRaw {
		t.Fatalf("fresh v2 did not restore authorized subscription: %v", err)
	}
}
