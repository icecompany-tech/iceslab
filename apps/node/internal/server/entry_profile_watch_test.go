package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func profileFixture() storeFile {
	rule := func(route, out, user string) json.RawMessage {
		return entryJSON(map[string]any{"type": "field", "vlessRoute": route, "user": []string{user}, "outboundTag": out})
	}
	rules := []json.RawMessage{
		rule("1", "cascade-link-out-chain-d1", entryBob),
		rule("5890", "cascade-link-out-chain-d2-p23", entryAlice),
		rule("65512", "cascade-link-out-chain-d0-p23", entryAlice),
		rule("2", "cascade-link-out-chain-d2", entryAlice),
		json.RawMessage(`{"type":"field","vlessRoute":"1,2,5890,65512","outboundTag":"blocked"}`),
	}
	st := storeFile{Entry: &entryFence{UserID: entryAlice, Generation: 3, Revision: 9, Request: entryDigest("fixture"), Phase: "active", Watched: true}}
	st.Chain = &dto.NodeChain{UserCore: &dto.ChainUserCore{Engine: "xray", Fragments: entryJSON(map[string]any{"routingRules": rules, "outbounds": []any{}})}}
	st.Policy = entryJSON(map[string]any{"rules": []any{}})
	return st
}

func TestProfileWatchColdRestore(t *testing.T) {
	st := profileFixture()
	prior := entryDigest(st)
	before, _, err := drawingFromStore(st, "xray@xray", "handover")
	if err != nil {
		t.Fatal("invalid setup")
	}
	closed, _, err := detachProfiles(st)
	if err != nil || closed.Entry.Watched || !closed.Entry.Interrupted || closed.Entry.Revision != 9 || entryDigest(st) != prior {
		t.Fatal("lost revision or mutated active drawing")
	}
	next, _, err := drawingFromStore(closed, "xray@xray", "handover")
	if err != nil || !next.closes(before) || next.BaseDigest != before.BaseDigest || !bytes.Equal(next.Policy, before.Policy) || len(next.RoutingRules) != 3 {
		t.Fatal("incorrect cold recovery")
	}
	for i, want := range []int{0, 3, 4} {
		if entryDigest(next.RoutingRules[i]) != entryDigest(before.RoutingRules[want]) {
			t.Fatal("changed ordinary grant or trap")
		}
	}
	if _, _, err = detachProfiles(closed); err == nil {
		t.Fatal("unwatched state accepted")
	}
	bad := before
	bad.RoutingRules = bad.RoutingRules[:4]
	if _, ok := bad.withoutProfiles(); ok {
		t.Fatal("missing final block")
	}
}

type watchedRouterStub struct{ entryStub }

func (a *watchedRouterStub) EntryDrawingProof(raw, policy json.RawMessage, pending bool) (string, string, bool) {
	_, proof, ok := a.entryStub.EntryDrawingProof(raw, policy, pending)
	return "handover", proof, ok
}

func TestProfileWatchReplacement(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &watchedRouterStub{}
	a.name = "xray"
	a.engine = "xray"
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	if writeStored(s.cfg.InboundsStorePath, profileFixture()) != nil {
		t.Fatal("stage fixture")
	}
	current := &profileResponse{revision: 9}
	s.profileWatch = current
	s.endProfileWatch(&profileResponse{revision: 9})
	if s.profileWatch != current || a.applies != 0 {
		t.Fatal("old stream closed successor")
	}
	s.endProfileWatch(current)
	st, err := readStored(s.cfg.InboundsStorePath)
	if err != nil || a.applies != 1 || len(a.rules) != 3 || !st.Entry.Interrupted || s.profileWatch != nil {
		t.Fatal("missed active watch loss")
	}
	s.endProfileWatch(current)
	if a.applies != 1 {
		t.Fatal("duplicate shutdown")
	}
}

func TestProfileWatchBootAndDowngrade(t *testing.T) {
	requireDurableRevisionFS(t)
	s := newServerWith(t, &fakeAdapter{name: "xray", engine: "xray"})
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "restore.json")
	st := profileFixture()
	entryCall(t, s, "/applyInboundsProfiled", st.ApplyInboundsRequest, "", 409)
	entryCall(t, s, "/applyInbounds", st.ApplyInboundsRequest, "", 409)
	if writeStored(s.cfg.InboundsStorePath, st) != nil {
		t.Fatal("fixture")
	}
	s.restoreFromStore(t.Context())
	next, err := readStored(s.cfg.InboundsStorePath)
	if err != nil || next.Entry.Watched || !next.Entry.Interrupted || unguardedProfilePush(next.ApplyInboundsRequest) {
		t.Fatal("cold boot replayed an unguarded grant")
	}
}

type stoppingProfileStub struct {
	watchedRouterStub
	stopped bool
}

func (a *stoppingProfileStub) Stop(context.Context) error { a.stopped = true; return nil }

func TestProfileWatchAmbiguousOwner(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &stoppingProfileStub{}
	a.name, a.engine = "xray", "xray"
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	st := profileFixture()
	if writeStored(s.cfg.InboundsStorePath, st) != nil {
		t.Fatal("fixture")
	}
	s.profileWatch = &profileResponse{revision: 9}
	s.checkProfileOwner(t.Context(), a)
	if a.stopped {
		t.Fatal("stopped proven owner")
	}
	// Reproduce the visible file after rename and before a failed fsync.
	st.Entry.Revision = 10
	st.Entry.Phase = "pending"
	if writeStored(s.cfg.InboundsStorePath, st) != nil {
		t.Fatal("pending fixture")
	}
	s.checkProfileOwner(t.Context(), a)
	if !a.stopped || s.profileWatch != nil {
		t.Fatal("kept stale owner")
	}
	a.stopped = false
	s.profileWatch = &profileResponse{revision: 9}
	s.endProfileWatch(s.profileWatch)
	if !a.stopped {
		t.Fatal("mismatched disk revision bypassed shutdown")
	}
}

type blockedProfileStub struct {
	watchedRouterStub
	stopped   chan struct{}
	recovered bool
	attempts  int
	failOnce  bool
	path      string
}

func (a *blockedProfileStub) InterruptEntry(ctx context.Context) error { return a.Stop(ctx) }
func (a *blockedProfileStub) RestartClosedEntry(_ context.Context, raw, policy json.RawMessage) error {
	st, err := readStored(a.path)
	if err != nil || !st.Entry.Interrupted || st.Entry.Watched || unguardedProfilePush(st.ApplyInboundsRequest) {
		return context.Canceled
	}
	a.attempts++
	if a.failOnce && a.attempts == 1 {
		return context.DeadlineExceeded
	}
	a.recovered = true
	return a.watchedRouterStub.ApplyEntryDrawing(context.Background(), raw, policy, func() error { return nil })
}
func (a *blockedProfileStub) ApplyEntryDrawing(context.Context, json.RawMessage, json.RawMessage, func() error) error {
	// A stopped engine cannot stage a live update.
	return context.Canceled
}

func (a *blockedProfileStub) Stop(context.Context) error {
	select {
	case a.stopped <- struct{}{}:
	default:
	}
	return nil
}

func TestProfileWatchStopsDuringPush(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &blockedProfileStub{stopped: make(chan struct{}, 1)}
	a.name, a.engine = "xray", "xray"
	s := newServerWith(t, a)
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	if writeStored(s.cfg.InboundsStorePath, profileFixture()) != nil {
		t.Fatal("fixture")
	}
	a.path = s.cfg.InboundsStorePath
	s.profileLifetime = t.Context()
	p := &profileResponse{revision: 9}
	old := &profileResponse{revision: 8}
	s.pushMu.Lock()
	s.replaceProfileWatch(old, a)
	s.replaceProfileWatch(p, a)
	old.stopStalled()
	select {
	case <-a.stopped:
		s.pushMu.Unlock()
		t.Fatal("stale timer stopped successor")
	default:
	}
	done := make(chan struct{})
	go func() { defer close(done); s.endProfileWatch(p) }()
	select {
	case <-a.stopped:
	case <-time.After(5 * time.Second):
		t.Error("waiting on pushMu left grant live")
	}
	s.pushMu.Unlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup stuck")
	}
	if !a.recovered || a.applies != 1 || len(a.rules) != 3 || len(a.stopped) != 0 {
		t.Fatal("ordinary routes not safely restored after watchdog stop")
	}
	if p.live() {
		t.Fatal("stopped watch remained armed")
	}
}

func TestProfileWatchRetryAfterFailedRestart(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &blockedProfileStub{stopped: make(chan struct{}, 1), failOnce: true}
	a.name, a.engine = "xray", "xray"
	s := newServerWith(t, a)
	s.profileLifetime = t.Context()
	s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	a.path = s.cfg.InboundsStorePath
	if writeStored(a.path, profileFixture()) != nil {
		t.Fatal("fixture")
	}
	p := &profileResponse{revision: 9}
	s.replaceProfileWatch(p, a)
	p.stopStalled()
	s.endProfileWatch(p)
	for until := time.Now().Add(4 * time.Second); ; {
		s.pushMu.RLock()
		ok := a.recovered && a.applies == 1 && a.attempts == 2 && len(a.rules) == 3 && s.profileWatch == nil
		s.pushMu.RUnlock()
		if ok {
			break
		}
		if time.Now().After(until) {
			t.Fatal("ordinary recovery missed transient launch failure")
		}
		time.Sleep(25 * time.Millisecond)
	}
	st, raw, err := detachProfiles(profileFixture())
	if err != nil {
		t.Fatal("closed fixture")
	}
	owner := entryDigest(st)
	st.Entry.Revision++
	if writeStored(a.path, st) != nil {
		t.Fatal("replacement")
	}
	s.retryInterrupted(t.Context(), a, a, owner, raw, st.Policy)
	if a.attempts != 2 {
		t.Fatal("replayed an obsolete closed revision")
	}
}

func TestProfileWatchRequiresAuthenticatedStream(t *testing.T) {
	s := &Server{}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/reconcileEntryUserWatchedProfiled", nil)
	w := httptest.NewRecorder()
	s.handleWatchedProfile(w, r)
	if w.Code != 400 || s.profileWatch != nil {
		t.Fatal("unauthenticated enrollment")
	}
}
