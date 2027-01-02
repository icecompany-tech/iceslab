package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/hysteria"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/mieru"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func scopedRevisionRequest(t *testing.T, rev int64, ids ...string) string {
	t.Helper()
	add := dto.AddUserRequest{
		UserID: revisionTestID, Username: "sample", InboundIDs: &ids,
		Credentials: dto.ProtocolCredentials{XrayUUID: "synthetic", HysteriaPassword: "synthetic"},
	}
	body, err := json.Marshal(struct {
		UserID   string             `json:"userId"`
		Revision int64              `json:"revision"`
		Add      dto.AddUserRequest `json:"add"`
	}{revisionTestID, rev, add})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func revisionTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func TestReconcileUserSingleListenerAndScopedSibling(t *testing.T) {
	requireDurableRevisionFS(t)
	recordFirewall(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "hysteria.yaml")
	// Callback-only lifecycle: the real adapter writes its single listener
	// config and enforces membership in its auth map, without a systemd unit.

	hy := hysteria.New(hysteria.Config{ConfigPath: configPath, Hostname: "node.example", AuthCallbackPort: revisionTCPPort(t)}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := hy.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := hy.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	x := &scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s := newRevisionServer(t, filepath.Join(dir, "inbounds.json"), hy, x)
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{
		{ID: "hy1", Protocol: "hysteria", Port: 28441, Config: json.RawMessage(`{}`)},
		{ID: "x1", Protocol: "xray", Config: json.RawMessage(`{}`)},
		{ID: "x2", Protocol: "xray", Config: json.RawMessage(`{}`)},
	}}
	s.applyPush(t.Context(), push)
	assertNative := func(want bool) {
		t.Helper()
		stats, err := hy.GetStats()
		if err != nil || slices.ContainsFunc(stats.Users, func(u core.UserStats) bool { return u.UserID == revisionTestID }) != want {
			t.Fatal("wrong native Hysteria membership")
		}
	}
	if !hy.Healthy() || hy.Installed() {
		t.Fatal("expected a live callback without a proxy binary")
	}
	wantRevision(t, s, scopedRevisionRequest(t, 1, "hy1", "x2"), 503)
	assertNative(false)
	// A legacy grant in the callback table must be cleared even when a new
	// push has acknowledged more bindings than this adapter can retain.
	if err := hy.AddUser(core.User{UserID: revisionTestID, HysteriaPassword: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	assertNative(true)

	push.Inbounds = append(push.Inbounds, dto.InboundDto{ID: "hy2", Protocol: "hysteria", Port: 28442, Config: json.RawMessage(`{}`)})
	s.applyPush(t.Context(), push)
	cfg, err := os.ReadFile(configPath)
	if err != nil || !strings.HasPrefix(string(cfg), "listen: :28442\n") || s.accepted["hy1"] != hy || s.accepted["hy2"] != hy {
		t.Fatal("expected two accepted bindings but only the last Hysteria listener in its configuration")
	}
	for i, selected := range [][]string{{"hy1", "x1"}, {"hy2", "x1"}, {"hy1", "hy2", "x1"}} {
		wantRevision(t, s, scopedRevisionRequest(t, int64(i+2), selected...), 503)
		assertNative(false)
		if !slices.Equal(x.on[len(x.on)-1], []string{"x1"}) || len(x.added) != 0 {
			t.Fatal("sibling lost its exact scope")
		}
	}
	wantRevision(t, s, scopedRevisionRequest(t, 5, "x2"), 200)
	assertNative(false)
	if !slices.Equal(x.on[len(x.on)-1], []string{"x2"}) {
		t.Fatal("failed to change sibling scope")
	}
	// Correcting the binding count does not make a callback-only core ready.
	// The unselected sibling must still be revoked in the same operation.
	push.Inbounds = push.Inbounds[1:]
	s.applyPush(t.Context(), push)
	wantRevision(t, s, scopedRevisionRequest(t, 6, "hy2"), 503)
	assertNative(false)
	if !slices.Contains(x.removed, revisionTestID) {
		t.Fatal("scoped sibling was not revoked")
	}
	wantRevision(t, s, revisionRequest(7, false), 200)
	assertNative(false)
}

func TestReconcileUserWholeCoreMieruScope(t *testing.T) {
	a := mieru.New(mieru.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s := newServerWith(t, a)
	s.owners = map[string]core.CoreAdapter{"m1": a, "m2": a}
	if !s.supportsGrant(a, 2) || s.supportsGrant(a, 1) {
		t.Fatal("Mieru accepts only the complete set of retained inbounds")
	}
}

func TestReconcileUserCachedGrantRequiresSelectedCore(t *testing.T) {
	requireDurableRevisionFS(t)
	x := &scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	other := &fakeAdapter{name: "naive", failOnStats: true}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), x, other)
	req := scopedRevisionRequest(t, 12, "in2")
	wantRevision(t, s, req, 200)
	wantRevision(t, s, req, 200)
	if len(x.on) != 1 || len(other.removed) != 1 {
		t.Fatal("healthy retry repeated effects")
	}
	x.failOnStats = true
	wantRevision(t, s, req, 503)
	if len(x.on) != 1 {
		t.Fatal("cached check granted on a stopped core")
	}
	state, err := s.revisions.load(revisionTestID)
	if err != nil || state.Revision != 12 || state.AppliedBy != "" {
		t.Fatal("lost readiness must require repair")
	}
	x.failOnStats = false
	wantRevision(t, s, req, 200)
	wantRevision(t, s, req, 200)
	if len(x.on) != 2 || !slices.Equal(x.on[1], []string{"in2"}) {
		t.Fatal("recovery did not reapply the exact scope once")
	}
	x.failOnStats = true
	wantRevision(t, s, revisionRequest(13, false), 200)
	wantRevision(t, s, revisionRequest(13, false), 200)
	if len(x.removed) != 1 {
		t.Fatal("cached revocation depended on core readiness")
	}
}

func TestReconcileUserCachedGrantRechecksScope(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &fakeAdapter{name: "hysteria"}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), a)
	s.owners = map[string]core.CoreAdapter{"first": a}
	s.accepted = s.owners
	req := scopedRevisionRequest(t, 12, "first")
	wantRevision(t, s, req, 200)
	// Simulate an existing receipt from before the second legacy binding was
	// detected. Even a matching epoch must check what this adapter can serve.
	s.owners["second"] = a
	wantRevision(t, s, req, 503)
	if len(a.added) != 1 || len(a.removed) != 1 {
		t.Fatal("ambiguous cached grant remained installed")
	}
	delete(s.owners, "second")
	wantRevision(t, s, req, 200)
	if len(a.added) != 2 {
		t.Fatal("corrected scope did not recover")
	}
}
