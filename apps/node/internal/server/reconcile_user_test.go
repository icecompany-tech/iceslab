package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const revisionTestID = "abcdef00-0000-4000-8000-000000000001"

func newRevisionServer(t *testing.T, path string, adapters ...core.CoreAdapter) *Server {
	t.Helper()
	s := newServerWith(t, adapters...)
	s.revisions = newUserRevisionStore(path)
	if len(adapters) > 0 {
		s.accepted = map[string]core.CoreAdapter{"in1": adapters[0], "in2": adapters[0]}
		s.owners = s.accepted
	}
	return s
}

func revisionRequest(rev int, grant bool) string {
	body := fmt.Sprintf(`{"userId":"%s","revision":%d`, revisionTestID, rev)
	if grant {
		body += fmt.Sprintf(`,"add":{"userId":"%s","username":"sample","credentials":{"xrayUuid":"synthetic-test-value"},"inboundIds":["in1","in2"]}`, revisionTestID)
	}
	return body + "}"
}

func sendRevision(s *Server, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/reconcileUser", strings.NewReader(body)))
	return rr
}

func wantRevision(t *testing.T, s *Server, body string, code int) {
	t.Helper()
	rr := sendRevision(s, body)
	if rr.Code != code {
		t.Fatalf("HTTP %d, want %d: %s", rr.Code, code, rr.Body.String())
	}
	if code == 200 {
		var want reconcileRequest
		json.Unmarshal([]byte(body), &want)
		wantBody := fmt.Sprintf(`{"ok":true,"userId":%q,"revision":%d}`, strings.ToLower(want.UserID), want.Revision)
		if strings.TrimSpace(rr.Body.String()) != wantBody {
			t.Fatalf("unexpected receipt %s", rr.Body.String())
		}
	}
}

func requireDurableRevisionFS(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the Linux node uses POSIX directory permissions, flock and directory fsync")
	}
}

func TestReconcileUserAccountsForSharedSecretWithoutAcknowledging(t *testing.T) {
	requireDurableRevisionFS(t)
	x := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	mtg := &fakeAdapter{name: "mtproto"}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), x, mtg)
	wantRevision(t, s, revisionRequest(5, true), 200)
	// The previous success must not hide a newly configured shared-secret inbound.
	s.accepted["shared"] = mtg
	rr := sendRevision(s, revisionRequest(5, true))
	if rr.Code != 501 || !strings.Contains(rr.Body.String(), "ACCOUNTING_ONLY") {
		t.Fatalf("unexpected response %d %s", rr.Code, rr.Body.String())
	}
	grantBoth := strings.Replace(revisionRequest(6, true), `"in1","in2"`, `"in1","in2","shared"`, 1)
	wantRevision(t, s, grantBoth, 501)
	wantRevision(t, s, grantBoth, 501) // identical accounting-only receipt, no repeated changes
	wantRevision(t, s, revisionRequest(7, false), 501)
	if len(x.removed) != 1 || len(mtg.added) != 1 || len(mtg.removed) == 0 {
		t.Fatal("accounting-only receipt prevented other adapter changes")
	}
	wantRevision(t, s, grantBoth, 409)
	delete(s.accepted, "shared")
	wantRevision(t, s, revisionRequest(7, false), 200)
}

func TestReconcileUserValidatesBeforeEffects(t *testing.T) {
	adapter := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), adapter)
	for _, body := range []string{
		strings.ReplaceAll(revisionRequest(1, false), revisionTestID, "../elsewhere"),
		revisionRequest(0, false), revisionRequest(-1, false),
		strings.Replace(revisionRequest(1, true), `"inboundIds":["in1","in2"]`, `"inboundIds":[]`, 1),
		strings.Replace(revisionRequest(1, true), `,"inboundIds":["in1","in2"]`, "", 1),
		strings.Replace(revisionRequest(1, true), revisionTestID, "abcdef00-0000-4000-8000-000000000002", 1),
		strings.TrimSuffix(revisionRequest(1, false), "}") + `,"add":null}`,
		strings.Replace(revisionRequest(1, true), `"add":`, `"ad":`, 1),
		revisionRequest(1, false) + " {}",
	} {
		wantRevision(t, s, body, 400)
	}
	if len(adapter.added)+len(adapter.removed) != 0 {
		t.Fatal("validation reached adapter")
	}
	if _, err := os.Stat(s.revisions.dir); !os.IsNotExist(err) {
		t.Fatal("validation reached store")
	}
}

func TestReconcileUserWatermarkAndRestart(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	a := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	s := newRevisionServer(t, path, a)
	wantRevision(t, s, revisionRequest(11, true), 200)
	same := strings.Replace(revisionRequest(11, true), `"in1","in2"`, `"in2","in1","in2"`, 1)
	wantRevision(t, s, same, 200)
	wantRevision(t, s, revisionRequest(11, false), 409)
	wantRevision(t, s, revisionRequest(10, false), 409)
	if len(a.added) != 1 || len(a.removed) != 0 {
		t.Fatal("duplicate/stale request modified core")
	}

	file := filepath.Join(s.revisions.dir, revisionTestID)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "synthetic") || strings.Contains(string(b), "sample") || strings.Contains(string(b), "in1") {
		t.Fatal("undesired user material in revision state")
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(file)
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("unexpected file permissions")
		}
		st, err = os.Stat(s.revisions.dir)
		if err != nil || st.Mode().Perm() != 0700 {
			t.Fatal("unexpected directory permissions")
		}
	}
	// Rehydrate volatile user maps once on a new agent process.
	bAdapter := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	s = newRevisionServer(t, path, bAdapter)
	wantRevision(t, s, revisionRequest(10, true), 409)
	wantRevision(t, s, same, 200)
	wantRevision(t, s, same, 200)
	if len(bAdapter.added) != 1 {
		t.Fatal("restart did not rebuild user exactly once")
	}
	wantRevision(t, s, revisionRequest(12, false), 200)
	wantRevision(t, s, revisionRequest(11, true), 409)
	if len(bAdapter.removed) != 1 {
		t.Fatal("removal did not reach adapter")
	}
}

type uncertainUserAdapter struct {
	fakeAdapter
	failRemove, failSync bool
	synced               int
}

func (a *uncertainUserAdapter) RemoveUser(id string) error {
	a.removed = append(a.removed, id)
	if a.failRemove {
		return errors.New("synthetic adapter refusal")
	}
	return nil
}
func (a *uncertainUserAdapter) SyncUserState(id string) error {
	a.synced++
	if a.failSync {
		return errors.New("synthetic resync refusal")
	}
	return nil
}

func TestReconcileUserPendingCanOnlyMoveForward(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	a := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	b := &uncertainUserAdapter{fakeAdapter: fakeAdapter{name: "naive", failOnStats: true}, failRemove: true}
	s := newRevisionServer(t, path, a, b)
	wantRevision(t, s, revisionRequest(4, true), 503)
	state, err := s.revisions.load(revisionTestID)
	if err != nil || state.Revision != 4 || state.AppliedBy != "" {
		t.Fatalf("pending state %+v error %v", state, err)
	}
	if len(a.added) != 1 || len(b.removed) != 1 {
		t.Fatal("partial change not exercised")
	}
	s = newRevisionServer(t, path, a, b)
	wantRevision(t, s, revisionRequest(3, true), 409)
	wantRevision(t, s, revisionRequest(4, false), 409)
	b.failRemove = false
	b.failSync = true
	wantRevision(t, s, revisionRequest(5, false), 503)
	wantRevision(t, s, revisionRequest(4, true), 409)
	b.failSync = false
	wantRevision(t, s, revisionRequest(5, false), 200)
	if b.synced != 2 {
		t.Fatal("retry skipped repair of a cached state")
	}
}

// Models the multi-inbound whole-core capability exercised by these ledger tests.
type retainedUserAdapter struct{ fakeAdapter }

func (*retainedUserAdapter) RetainInbounds([]string) error { return nil }

type waitingUserAdapter struct {
	retainedUserAdapter
	entered, release chan struct{}
}

func (a *waitingUserAdapter) AddUser(u core.User) error {
	close(a.entered)
	<-a.release
	return a.fakeAdapter.AddUser(u)
}

func TestReconcileUserSerializesTheSameUser(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &waitingUserAdapter{retainedUserAdapter: retainedUserAdapter{fakeAdapter{name: "xray"}}, entered: make(chan struct{}), release: make(chan struct{})}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), a)
	first := make(chan int, 1)
	go func() { first <- sendRevision(s, revisionRequest(2, true)).Code }()
	select {
	case <-a.entered:
	case code := <-first:
		t.Fatalf("returned %d before adapter", code)
	case <-time.After(4 * time.Second):
		t.Fatal("adapter never entered")
	}
	state, err := s.revisions.load(revisionTestID)
	if err != nil || state.Revision != 2 || state.AppliedBy != "" {
		t.Fatalf("pending watermark missing before effect: %v", err)
	}
	// The replacement process has different Go locks and an independent epoch.
	replacement := newRevisionServer(t, filepath.Join(filepath.Dir(s.revisions.dir), "inbounds.json"), a)
	second := make(chan int, 1)
	go func() { second <- sendRevision(replacement, revisionRequest(3, false)).Code }()
	select {
	case code := <-second:
		t.Fatalf("another revision returned %d before its predecessor", code)
	case <-time.After(30 * time.Millisecond):
	}
	close(a.release)
	if <-first != 200 || <-second != 200 || len(a.removed) != 1 || len(a.added) != 1 {
		t.Fatal("revisions not applied in order")
	}
	wantRevision(t, s, revisionRequest(2, true), 409)
}

func TestReconcileUserRechecksRefusedInboundAfterPush(t *testing.T) {
	requireDurableRevisionFS(t)
	a := &retainedUserAdapter{fakeAdapter{name: "xray", engine: "xray"}}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), a)
	push := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{
		{ID: "in1", Protocol: "xray", Config: json.RawMessage(`{}`)},
		{ID: "in2", Protocol: "xray", Config: json.RawMessage(`{}`)},
	}}
	s.applyPush(context.Background(), push)
	wantRevision(t, s, revisionRequest(8, true), 200)
	s.applyPush(context.Background(), push)
	wantRevision(t, s, revisionRequest(8, true), 200)
	if len(a.added) != 1 {
		t.Fatal("identical binding push repeated a completed grant")
	}
	a.failOnApply = "refused"
	s.applyPush(context.Background(), push)
	wantRevision(t, s, revisionRequest(8, true), 503)
	if len(a.added) != 1 || len(a.removed) != 1 {
		t.Fatal("failed binding received a grant")
	}
	a.failOnApply = ""
	s.applyPush(context.Background(), push)
	wantRevision(t, s, revisionRequest(8, true), 200)
}

func TestReconcileUserScopeAndStateFailures(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	a := &retainedUserAdapter{fakeAdapter{name: "xray"}}
	s := newRevisionServer(t, path, a)
	// The adapter cannot represent a subset of its two inbounds.
	wantRevision(t, s, strings.Replace(revisionRequest(1, true), `"in1","in2"`, `"in2"`, 1), 503)
	s.owners = map[string]core.CoreAdapter{"in1": a, "in2": a}
	delete(s.accepted, "in2")
	wantRevision(t, s, revisionRequest(2, true), 503)
	if len(a.added) != 0 {
		t.Fatal("widened scope")
	}
	s.owners = map[string]core.CoreAdapter{"in1": a, "in2": a}
	s.accepted = s.owners
	a.failOnStats = true
	wantRevision(t, s, revisionRequest(3, true), 503)
	if err := os.WriteFile(filepath.Join(s.revisions.dir, revisionTestID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	n := len(a.removed)
	wantRevision(t, s, revisionRequest(4, false), 503)
	if len(a.removed) != n {
		t.Fatal("corrupted state touched adapter")
	}
	wantRevision(t, newRevisionServer(t, "", a), revisionRequest(5, false), 503)
}
