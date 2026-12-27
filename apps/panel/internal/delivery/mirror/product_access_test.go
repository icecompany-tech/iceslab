package mirror_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestManagedProductNarrowsSubscriptionAndOperatorEndpoints(t *testing.T) {
	s := extendedFixture()
	s.DirectSettings.Full.JSONCatalog = true
	s.DirectSettings.Full.ClientFormats = true
	s.DirectSettings.Full.RequestPolicy.Rules = []snapshot.RequestRule{{ID: "json", Pattern: "^ProductFixture/", Format: "json"}}
	s.DirectHosts[0].Full.PublicJSON = json.RawMessage(`{"alpn":[],"disableForFormats":[],"allowInsecure":false,"securityLayer":"none","engine":"xray"}`)
	s.DirectHosts[0].Full.ClientFormatBlocks = &[]string{}
	s.Users[0].TrafficUsedBytes = new(int64)
	u := &s.Users[0]
	u.ID = uuid.NewString()
	user := uuid.MustParse(u.ID)
	grantsHost, neighbor := uuid.New(), uuid.New()
	u.SquadIDs = []string{grantsHost.String(), neighbor.String()}
	product, binding, node, profile, host := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	h := &s.DirectHosts[0]
	h.ID, h.BindingID, h.NodeID, h.ProfileID = host.String(), binding.String(), node.String(), profile.String()
	h.Hidden = false
	h.Link.Host = "managed.example"
	s.Squads = []contract.SquadRecord{
		{ID: grantsHost.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{h.ProfileID}, HostIDs: []string{h.ID}}},
		{ID: neighbor.String(), HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{h.ProfileID}, HostIDs: []string{uuid.NewString()}}},
	}
	legacy := *h
	legacy.ID, legacy.BindingID, legacy.ProfileID = uuid.NewString(), uuid.NewString(), uuid.NewString()
	legacy.Link.Host = "legacy.example"
	alias := *h
	alias.ID = uuid.NewString()
	alias.Link.Host = "neighbor-alias.example"
	s.Squads[1].HostGrant.HostIDs = []string{alias.ID}
	s.DirectHosts = append(s.DirectHosts, legacy, alias)
	s.Squads[0].HostGrant.ProfileIDs = append(s.Squads[0].HostGrant.ProfileIDs, legacy.ProfileID)
	s.Squads[0].HostGrant.HostIDs = append(s.Squads[0].HostGrant.HostIDs, legacy.ID)
	b := productaccess.Binding{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}
	assigned := productaccess.Assignment{ID: uuid.New(), ProductID: product, UserID: user, Version: 1, ExpiresAt: at.Add(time.Hour)}
	squadAssigned := assigned
	squadAssigned.UserID, squadAssigned.SquadID = uuid.Nil, grantsHost
	adjacent := squadAssigned
	adjacent.SquadID = neighbor
	deny := adjacent
	deny.ID, deny.Denied = uuid.New(), true
	revoked := assigned
	revoked.Revoked = true
	foreign := assigned
	foreign.UserID = uuid.New()
	expired := assigned
	expired.ExpiresAt = at
	leased := assigned
	leased.ID, leased.LeaseID, leased.LeaseVersion = uuid.New(), uuid.New(), 1
	expiredLease := leased
	expiredLease.ExpiresAt = at
	wrongNode := b
	wrongNode.NodeID = uuid.New()
	wrongProfile := b
	wrongProfile.ProfileID = uuid.New()
	retired := b
	retired.Active = false
	for _, tc := range []struct {
		name        string
		bind        *productaccess.Binding
		assignments []productaccess.Assignment
		show        bool
	}{
		{"legacy", nil, nil, true},
		{"missing assignment", &b, nil, false},
		{"user grant", &b, []productaccess.Assignment{assigned}, true},
		{"granting squad", &b, []productaccess.Assignment{squadAssigned}, true},
		{"unrelated squad", &b, []productaccess.Assignment{adjacent}, false},
		{"deny in unrelated membership", &b, []productaccess.Assignment{assigned, deny}, false},
		{"revoked", &b, []productaccess.Assignment{revoked}, false},
		{"foreign user", &b, []productaccess.Assignment{foreign}, false},
		{"expired", &b, []productaccess.Assignment{expired}, false},
		{"private lease", &b, []productaccess.Assignment{leased}, false},
		{"active private lease blocks squad allow", &b, []productaccess.Assignment{squadAssigned, leased}, false},
		{"expired private lease blocks squad allow", &b, []productaccess.Assignment{squadAssigned, expiredLease}, false},
		{"private denial still wins", &b, []productaccess.Assignment{assigned, {ID: uuid.New(), ProductID: product, UserID: user, Version: 1, LeaseID: uuid.New(), LeaseVersion: 1, ExpiresAt: at.Add(time.Hour), Denied: true}}, false},
		{"wrong node", &wrongNode, []productaccess.Assignment{assigned}, false},
		{"wrong profile", &wrongProfile, []productaccess.Assignment{assigned}, false},
		{"retired binding", &retired, []productaccess.Assignment{assigned}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := s
			if tc.bind != nil {
				current.ProductAccess = &productaccess.Policy{Bindings: []productaccess.Binding{*tc.bind}, Assignments: tc.assignments}
			}
			fp, err := snapshot.Fingerprint(current)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := snapshot.Encode(current)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := snapshot.DecodeTagged(bytes.NewReader(wire), fp)
			if err != nil {
				t.Fatal(err)
			}
			wantFormat := snapshot.FormatVersion
			if tc.bind != nil {
				wantFormat = snapshot.ProductAccessFormat
			}
			if decoded.Format != wantFormat {
				t.Fatalf("format=%d, want %d", decoded.Format, wantFormat)
			}
			m := mirror.New(kernel.FixedClock(at))
			if err := m.Apply(fp, decoded, nil); err != nil {
				t.Fatal(err)
			}
			for _, format := range []string{"raw", "json", "xrayjson", "xrayjson-array"} {
				got, err := m.DirectBody(testToken, format)
				if err != nil || !strings.Contains(got, "legacy.example") || strings.Contains(got, "managed.example") != tc.show {
					t.Errorf("%s: legacy or managed host not as expected: %v", format, err)
				}
			}
			auto, err := m.RequestBody(testToken, mirror.ClientRequest{UserAgent: "ProductFixture/1"})
			if err != nil || !strings.Contains(auto, "legacy.example") || strings.Contains(auto, "managed.example") != tc.show {
				t.Errorf("automatic JSON got wrong endpoints: %v", err)
			}
			sub, ok := m.Lookup(u.TokenSHA256)
			if !ok {
				t.Fatal("account missing from mirror")
			}
			endpoints, err := sub.OperatorEndpoints(at, "")
			want := 1
			if tc.show {
				want++
			}
			if tc.name == "legacy" || tc.name == "user grant" {
				want++
			}
			if tc.name == "unrelated squad" {
				// The assignment grants only the other alias on the same binding.
				want++
			}
			aliasVisible := slices.ContainsFunc(endpoints.Endpoints, func(e delivery.OperatorEndpoint) bool {
				return e.Host == "neighbor-alias.example"
			})
			if aliasVisible != (tc.name == "legacy" || tc.name == "user grant" || tc.name == "unrelated squad") {
				t.Error("wrong same-binding alias visibility")
			}
			if err != nil || len(endpoints.Endpoints) != want {
				t.Fatalf("operator endpoints=%d, want %d: %v", len(endpoints.Endpoints), want, err)
			}
		})
	}

	// A move keeps the product assignment while fencing the original binding.
	moved := b
	moved.BindingID, moved.NodeID, moved.Version = uuid.New(), uuid.New(), 2
	retired.Version = 2
	after := s
	hostAfter := s.DirectHosts[0]
	hostAfter.ID, hostAfter.BindingID, hostAfter.NodeID = uuid.NewString(), moved.BindingID.String(), moved.NodeID.String()
	hostAfter.Link.Host = "replacement.example"
	after.DirectHosts = append(append([]snapshot.DirectHost(nil), s.DirectHosts...), hostAfter)
	after.Squads[0].HostGrant.HostIDs = append(after.Squads[0].HostGrant.HostIDs, hostAfter.ID)
	after.ProductAccess = &productaccess.Policy{Bindings: []productaccess.Binding{retired, moved}, Assignments: []productaccess.Assignment{assigned}}
	current := after
	now := at
	clock := productTestClock(func() time.Time { return now })
	p := snapshot.NewPublisher(func(context.Context) (snapshot.Snapshot, error) { return current, nil }, clock)
	if _, err := p.Rebuild(t.Context()); err != nil {
		t.Fatal(err)
	}
	m := mirror.New(clock)
	server := httptest.NewServer(snapshot.Handler(p, time.Millisecond))
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Encoding", "gzip")
	res, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	oldWire, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get(snapshot.FormatHeader) != strconv.Itoa(snapshot.ProductAccessFormat) {
		t.Fatal("publisher did not advertise the mandatory product format")
	}
	oldHeaders := res.Header.Clone()
	var replay bool
	client := &http.Client{Transport: productTestTransport(func(r *http.Request) (*http.Response, error) {
		if replay {
			// Exercise both freshness checks even if a misbehaving upstream
			// attaches the new nonce to previously read records.
			headers := oldHeaders.Clone()
			headers.Set(snapshot.ReadProofHeader, r.Header.Get(snapshot.ReadProofHeader))
			return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(bytes.NewReader(oldWire))}, nil
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	pull := mirror.NewPuller(client, server.URL, m, nil)
	if err := pull.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err := m.DirectBody(testToken, "raw")
	if err != nil || strings.Contains(out, "managed.example") || !strings.Contains(out, "replacement.example") || !strings.Contains(out, "legacy.example") {
		t.Fatalf("replacement did not preserve the product and fence the old binding: %v", err)
	}
	if err := pull.Once(t.Context()); err != nil {
		t.Fatal(err)
	}

	prepared, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw"})
	if err != nil {
		t.Fatal(err)
	}
	now = at.Add(2 * time.Minute)
	replay = true
	if err := pull.Once(t.Context()); !errors.Is(err, snapshot.ErrBroken) {
		t.Fatalf("expired product snapshot was accepted: %v", err)
	}
	replay = false
	check := func(body string, err error) {
		t.Helper()
		if err != nil || strings.Contains(body, "replacement.example") || !strings.Contains(body, "legacy.example") {
			t.Fatalf("stale or withdrawn binding was delivered: %v", err)
		}
	}
	check(m.DirectBody(testToken, "raw"))
	check(prepared.Render(now))

	// A fresh unchanged read restores availability. A fresh revoked policy
	// immediately fences even a previously prepared request.
	if err := pull.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err = m.DirectBody(testToken, "raw")
	if err != nil || !strings.Contains(out, "replacement.example") {
		t.Fatalf("fresh managed confirmation did not restore the host: %v", err)
	}
	prepared, err = m.Prepare(testToken, mirror.ClientRequest{Format: "raw"})
	if err != nil {
		t.Fatal(err)
	}
	// The unchanged body was confirmed again before the revoke, so its
	// older proof is still inside the two-minute window during replay.
	oldHeaders.Set(snapshot.CheckedAtHeader, now.Format(time.RFC3339Nano))
	withdrawn := *after.ProductAccess
	withdrawn.Assignments = []productaccess.Assignment{revoked}
	current.ProductAccess = &withdrawn
	now = now.Add(time.Second)
	if err := pull.Once(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(m.DirectBody(testToken, "raw"))
	check(prepared.Render(now))
	replay = true
	if err := pull.Once(t.Context()); !errors.Is(err, mirror.ErrSnapshotSuperseded) {
		t.Fatalf("old managed snapshot restored revoked policy: %v", err)
	}
	replay = false
	check(m.DirectBody(testToken, "raw"))
	legacyFingerprint, err := snapshot.Fingerprint(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(legacyFingerprint, s, nil); !errors.Is(err, snapshot.ErrBroken) {
		t.Fatalf("restricted mirror accepted a legacy downgrade: %v", err)
	}

	after.ProductAccess.Bindings = append(after.ProductAccess.Bindings, retired)
	if _, err := snapshot.Encode(after); !errors.Is(err, snapshot.ErrBroken) {
		t.Fatalf("duplicate managed binding was accepted: %v", err)
	}
}

type productTestClock func() time.Time

func (c productTestClock) Now() time.Time { return c() }

type productTestTransport func(*http.Request) (*http.Response, error)

func (f productTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
