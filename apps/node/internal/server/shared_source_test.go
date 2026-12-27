package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// The single-user fixtures also exercise the registry after expiry or removal.
func (r *personalSourceRegistry) Load() *activePersonalSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.byUser) == 1 {
		for _, lease := range r.byUser {
			return lease
		}
	}
	return nil
}

type sharedSourceFixtureCore struct {
	fakeAdapter
	mu          sync.Mutex
	revisions   map[string]int64
	ready       bool
	uninstalled bool
}

func (a *sharedSourceFixtureCore) Installed() bool                               { return !a.uninstalled }
func (a *sharedSourceFixtureCore) SharedSourceReady() bool                       { return a.ready }
func (*sharedSourceFixtureCore) PersonalSourceIdentityMatches(core.User) bool    { return true }
func (*sharedSourceFixtureCore) ServesPersonalSource(id string) bool             { return id == personalBinding }
func (*sharedSourceFixtureCore) AddUserOnSource(core.User, string, string) error { return nil }
func (a *sharedSourceFixtureCore) AddUserOnSourceLease(u core.User, _, _ string, revision int64, _ time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revisions[u.UserID] = revision
	return nil
}
func (a *sharedSourceFixtureCore) ExpirePersonalSourceLease(id string, revision int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revisions[id] == revision {
		delete(a.revisions, id)
	}
	return nil
}
func (a *sharedSourceFixtureCore) WithdrawPersonalSource(u core.User) error {
	return a.RemoveUser(u.UserID)
}
func (a *sharedSourceFixtureCore) RemoveUser(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.revisions, id)
	return nil
}

func TestReconcileSharedSourceKeepsUserTimersAndReceiptsIndependent(t *testing.T) {
	requireDurableRevisionFS(t)
	s, _, pinned := newPersonalSourceServer(t, filepath.Join(t.TempDir(), "inbounds.json"))
	x := &sharedSourceFixtureCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}, revisions: make(map[string]int64)}
	s.cfg.Adapters = []core.CoreAdapter{x}
	s.accepted[personalBinding] = x
	var commands [3]dto.PersonalSourceCommand
	for i, ip := range []string{"10.77.0.11", "10.77.0.11", "10.77.0.12"} {
		q := personalRequest(3, 30*time.Second)
		q.UserID = fmt.Sprintf("abcdef00-0000-4000-8000-00000000001%d", i)
		q.XrayUUID = fmt.Sprintf("abcdef00-0000-4000-8000-00000000002%d", i)
		q.LeaseID = fmt.Sprintf("abcdef00-0000-4000-8000-00000000003%d", i)
		q.LocalIP = ip
		if i == 0 {
			q.ExpiresAt = time.Now().Add(time.Second).UnixMilli()
		}
		commands[i] = q
		t.Cleanup(func() { s.forgetPersonalSourceLocked(q.UserID) })
		sendPersonalSource(t, s, pinned, q, 200)
	}
	renewed := commands[1]
	renewed.Revision++
	renewed.ExpiresAt = time.Now().Add(time.Minute).UnixMilli()
	sendPersonalSource(t, s, pinned, renewed, 200)
	sendPersonalSource(t, s, pinned, commands[1], 409)
	if s.personalSource.current(commands[0].UserID) == nil || s.personalSource.current(renewed.UserID).revision != 4 ||
		s.personalSource.current(commands[2].UserID).revision != 3 {
		t.Fatal("renewal replaced another user's timer")
	}
	if err := x.ExpirePersonalSourceLease(renewed.UserID, commands[1].Revision); err != nil {
		t.Fatal(err)
	}
	secondState := awaitClosedPersonalRevision(t, s, commands[0].UserID)
	if secondState.Revision != commands[0].Revision || s.personalSource.current(commands[0].UserID) != nil {
		t.Fatal("expiry closed the wrong lease or retained its timer")
	}
	sendPersonalSource(t, s, pinned, commands[0], 409)
	third := commands[2]
	response := sendRevision(s, string(entryJSON(reconcileRequest{UserID: third.UserID, Revision: 4})))
	if response.Code != 200 || s.personalSource.current(third.UserID) != nil {
		t.Fatal("ordinary explicit revocation did not close just the selected lease")
	}
	sendPersonalSource(t, s, pinned, third, 409)
	legacy := dto.AddUsersRequest{Users: []dto.AddUserRequest{{UserID: renewed.UserID}}}
	replay := entryCall(t, s, "/addUsers", legacy, "", 200)
	if !strings.Contains(replay.Body.String(), errMembershipRevisionRequired.Error()) {
		t.Fatal("unversioned roster attempted to replace the surviving source")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.revisions) != 1 || x.revisions[renewed.UserID] != renewed.Revision || s.personalSource.current(renewed.UserID) == nil {
		t.Fatal("expiry, revocation or roster replay removed the survivor")
	}
}

func TestHealthSharedSourceCapabilityRequiresReadyNativeXray(t *testing.T) {
	x := &sharedSourceFixtureCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}, ready: true}
	other := &sharedSourceFixtureCore{fakeAdapter: fakeAdapter{name: "xray", engine: "sing-box"}, ready: true}
	s := newRevisionServer(t, filepath.Join(t.TempDir(), "inbounds.json"), x, other)
	value := func(want bool) {
		t.Helper()
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var response map[string]json.RawMessage
		var cores []map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
			json.Unmarshal(response["cores"], &cores) != nil || len(cores) != 2 {
			t.Fatal("unexpected health response")
		}
		for _, core := range cores {
			if _, exists := core["sharedSourceV1"]; exists {
				t.Fatal("shared source leaked into the per-core statuses")
			}
		}
		if string(response["personalSourceV1"]) != "true" ||
			want && string(response["sharedSourceV1"]) != "true" ||
			!want && len(response["sharedSourceV1"]) != 0 {
			t.Fatal("health has the wrong top-level capability pair")
		}
	}
	value(true)
	x.ready = false
	value(false)
	x.ready = true
	x.uninstalled = true
	value(false)
	x.uninstalled = false
	x.failOnStats = true
	value(false)
}
