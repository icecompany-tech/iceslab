package server

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const (
	personalBinding   = "abcdef00-0000-4000-8000-000000000002"
	personalXrayID    = "abcdef00-0000-4000-8000-000000000003"
	personalLeaseID   = "abcdef00-0000-4000-8000-000000000004"
	ordinaryBinding   = "abcdef00-0000-4000-8000-000000000005"
	reassignedBinding = "abcdef00-0000-4000-8000-000000000006"
)

type personalSourceStub struct {
	fakeAdapter
	active       atomic.Bool
	grants       atomic.Int32
	withdrawals  atomic.Int32
	revision     atomic.Int64
	withdrawn    chan struct{}
	refuse       bool
	incompatible bool
}

func (*personalSourceStub) Installed() bool { return true }
func (*personalSourceStub) PersonalSourceIdentityMatches(u core.User) bool {
	return u.XrayUUID == personalXrayID
}
func (a *personalSourceStub) ServesPersonalSource(id string) bool {
	return (id == personalBinding || id == reassignedBinding) && !a.incompatible
}
func (a *personalSourceStub) AddUserOn(u core.User, _ []string) error {
	return a.AddUser(u)
}
func (a *personalSourceStub) AddUserOnAfterPersonalSource(u core.User, ids, blocked []string) error {
	if !slices.Equal(ids, []string{ordinaryBinding}) || !slices.Contains(blocked, personalBinding) {
		return errors.New("fixture saw an invalid handoff")
	}
	return a.AddUserOn(u, ids)
}
func (a *personalSourceStub) AddUserOnSource(_ core.User, _, _ string) error {
	a.grants.Add(1)
	if a.refuse {
		return errors.New("synthetic source refused")
	}
	a.active.Store(true)
	return nil
}
func (a *personalSourceStub) AddUserOnSourceLease(u core.User, id, ip string, revision int64, _ time.Time) error {
	if err := a.AddUserOnSource(u, id, ip); err != nil {
		return err
	}
	a.revision.Store(revision)
	return nil
}
func (a *personalSourceStub) ExpirePersonalSourceLease(id string, revision int64) error {
	if !a.revision.CompareAndSwap(revision, 0) {
		return nil
	}
	return a.WithdrawPersonalSource(core.User{UserID: id})
}
func (a *personalSourceStub) RemoveUser(id string) error {
	a.active.Store(false)
	return a.fakeAdapter.RemoveUser(id)
}

func TestPersonalSourceExpiryDoesNotWaitForPushLock(t *testing.T) {
	requireDurableRevisionFS(t)
	s, a, pin := newPersonalSourceServer(t, filepath.Join(t.TempDir(), "inbounds.json"))
	q := personalRequest(8, time.Second)
	sendPersonalSource(t, s, pin, q, 200)
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	select {
	case <-a.withdrawn:
	case <-time.After(4 * time.Second):
		t.Fatal("expiry waited for the occupied push lock")
	}
	if a.active.Load() || s.personalSource.Load() != nil {
		t.Fatal("expiry left the grant active")
	}
	if state := awaitClosedPersonalRevision(t, s, q.UserID); state.Revision != q.Revision {
		t.Fatal("expiry closed the wrong revision")
	}
}

func awaitClosedPersonalRevision(t *testing.T, s *Server, id string) userRevision {
	t.Helper()
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		state, err := s.revisions.load(id)
		if err != nil {
			t.Fatal(err)
		}
		if state.PersonalSource != nil && state.PersonalSource.Closed {
			// Wait for the directory sync before the test removes its fixture.
			unlock, err := s.revisions.lock(id)
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			return state
		}
	}
	t.Fatal("expiry did not persist the closed revision")
	return userRevision{}
}
func (a *personalSourceStub) WithdrawPersonalSource(core.User) error {
	a.active.Store(false)
	a.withdrawals.Add(1)
	select {
	case a.withdrawn <- struct{}{}:
	default:
	}
	return nil
}

func newPersonalSourceServer(t *testing.T, path string) (*Server, *personalSourceStub, *tls.ConnectionState) {
	t.Helper()
	a := &personalSourceStub{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}, withdrawn: make(chan struct{}, 1)}
	s := newRevisionServer(t, path, a)
	s.cfg.InboundsStorePath = path
	s.cfg.AWGAbsent = func() bool { return true }
	s.accepted[personalBinding] = a
	leaf := &x509.Certificate{Raw: []byte("synthetic pinned leaf")}
	pin := sha256.Sum256(leaf.Raw)
	s.cfg.Payload.PanelClientFingerprint = hex.EncodeToString(pin[:])
	tlsState := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{leaf},
		VerifiedChains: [][]*x509.Certificate{{leaf}}}
	t.Cleanup(func() {
		s.pushMu.Lock()
		defer s.pushMu.Unlock()
		s.forgetPersonalSourceLocked(revisionTestID)
	})
	return s, a, tlsState
}

func personalRequest(revision int64, ttl time.Duration) dto.PersonalSourceCommand {
	return dto.PersonalSourceCommand{UserID: revisionTestID, Revision: revision, BindingID: personalBinding,
		XrayUUID: personalXrayID, LocalIP: "203.0.113.11", LeaseID: personalLeaseID, LeaseVersion: 2,
		ExpiresAt: time.Now().Add(ttl).UnixMilli()}
}

func ordinaryPersonalFixture() string {
	grant := strings.Replace(revisionRequest(1, true), `"in1","in2"`, `"`+personalBinding+`"`, 1)
	return strings.Replace(grant, "synthetic-test-value", personalXrayID, 1)
}

func handoffGrant(t *testing.T, revision int64, ids ...string) (string, dto.AddUserRequest) {
	t.Helper()
	grant := dto.AddUserRequest{UserID: revisionTestID, Username: "fixture", InboundIDs: &ids,
		Credentials: dto.ProtocolCredentials{XrayUUID: personalXrayID}}
	return string(entryJSON(reconcileRequest{UserID: revisionTestID, Revision: revision, Add: entryJSON(grant)})), grant
}

func requirePersonalRosterRefused(t *testing.T, s *Server, a *personalSourceStub, grant dto.AddUserRequest) {
	t.Helper()
	users := []dto.AddUserRequest{grant}
	receipt := &confirmedRoster{token: "synthetic-current-receipt", ids: *grant.InboundIDs, adapters: []core.CoreAdapter{a}}
	s.pushMu.Lock()
	s.confirmed.Store(receipt)
	s.pushMu.Unlock()
	adds := len(a.added)
	for _, call := range []struct {
		path string
		body any
	}{
		{"/v2/addConfirmedUsers", map[string]any{"users": users, "onlyInboundIds": receipt.ids, "rosterReceipt": receipt.token}},
		{"/addUsers", dto.AddUsersRequest{Users: users}},
	} {
		w := entryCall(t, s, call.path, call.body, "", 200)
		var reply dto.AddUsersResponse
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.Results) != 1 ||
			reply.Results[0].OK || reply.Results[0].Error != errMembershipRevisionRequired.Error() {
			t.Fatalf("%s did not refuse the personal subject", call.path)
		}
	}
	if len(a.added) != adds {
		t.Fatal("an ordinary roster reached the adapter")
	}
}

func TestPersonalSourceHandoffRequiresConfirmedReleaseAndPreservesBindingHistory(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	s, a, pin := newPersonalSourceServer(t, path)
	s.accepted[ordinaryBinding], s.accepted[reassignedBinding] = a, a
	q := personalRequest(1, time.Minute)
	sendPersonalSource(t, s, pin, q, 200)
	other, _ := handoffGrant(t, 3, ordinaryBinding)
	wantRevision(t, s, other, 409)
	s.cfg.AWGAbsent = func() bool { return false }
	wantRevision(t, s, revisionRequest(2, false), 503)
	wantRevision(t, s, other, 409)
	if len(a.added) != 0 || a.active.Load() {
		t.Fatal("unconfirmed removal permitted an ordinary grant or left the source active")
	}
	s.cfg.AWGAbsent = func() bool { return true }
	wantRevision(t, s, revisionRequest(2, false), 200)
	mixed, _ := handoffGrant(t, 3, ordinaryBinding, personalBinding)
	wantRevision(t, s, mixed, 409)
	wantRevision(t, s, other, 200)
	wantRevision(t, s, revisionRequest(4, false), 200)
	q = personalRequest(5, time.Minute)
	q.BindingID = reassignedBinding
	sendPersonalSource(t, s, pin, q, 200)
	other, expected := handoffGrant(t, 7, ordinaryBinding)
	wantRevision(t, s, other, 409)
	wantRevision(t, s, revisionRequest(6, false), 200)
	wantRevision(t, s, other, 200)
	if len(a.added) != 2 || a.active.Load() {
		t.Fatal("expected just the two explicitly versioned alternate grants")
	}

	boot, fresh, _ := newPersonalSourceServer(t, path)
	boot.accepted[ordinaryBinding], boot.accepted[reassignedBinding] = fresh, fresh
	boot.accepted[personalBinding] = &fakeAdapter{name: "hysteria"}
	for _, id := range []string{personalBinding, reassignedBinding} {
		old, grant := handoffGrant(t, 8, id)
		wantRevision(t, boot, old, 409)
		requirePersonalRosterRefused(t, boot, fresh, grant)
		if err := boot.applyRosterUser(grant, true); !errors.Is(err, errMembershipRevisionRequired) {
			t.Fatal("an old binding was admitted from the full roster after reboot")
		}
	}
	if err := boot.applyRosterUser(expected, true); err != nil || len(fresh.added) != 1 {
		t.Fatal("the exact confirmed alternate grant could not be restored after reboot")
	}
	receipt := &confirmedRoster{token: "alternate-after-boot", ids: *expected.InboundIDs, adapters: []core.CoreAdapter{fresh}}
	boot.confirmed.Store(receipt)
	w := entryCall(t, boot, "/v2/addConfirmedUsers", map[string]any{
		"users": []dto.AddUserRequest{expected}, "onlyInboundIds": receipt.ids, "rosterReceipt": receipt.token,
	}, "", 200)
	var reply dto.AddUsersResponse
	if json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Results) != 1 || !reply.Results[0].OK || len(fresh.added) != 2 {
		t.Fatal("the bounded roster could not restore the exact alternate scope")
	}
	state, err := boot.revisions.load(revisionTestID)
	if err != nil || state.PersonalSource == nil || state.PersonalSource.RevokedAt != 6 ||
		!slices.Equal(state.PersonalSource.Bindings, []string{personalBinding, reassignedBinding}) {
		t.Fatal("the journal lost the confirmed release or either personal binding")
	}
}

func TestPersonalSourceUnknownBindingHistoryStaysClosed(t *testing.T) {
	requireDurableRevisionFS(t)
	s, a, _ := newPersonalSourceServer(t, filepath.Join(t.TempDir(), "inbounds.json"))
	s.accepted[ordinaryBinding] = a
	q := personalRequest(1, time.Minute)
	if err := s.revisions.prepare(); err != nil {
		t.Fatal(err)
	}
	old := userRevision{Revision: q.Revision, Digest: personalSourceDigest(q), PersonalSource: &personalSourceRevision{
		LeaseID: q.LeaseID, LeaseVersion: q.LeaseVersion, ExpiresAt: q.ExpiresAt, Closed: true,
	}}
	if err := s.revisions.save(q.UserID, old); err != nil {
		t.Fatal(err)
	}
	wantRevision(t, s, revisionRequest(2, false), 200)
	other, _ := handoffGrant(t, 3, ordinaryBinding)
	wantRevision(t, s, other, 409)
	if len(a.added) != 0 {
		t.Fatal("an old journal without binding history permitted ordinary access")
	}
}

func sendPersonalSource(t *testing.T, s *Server, tlsState *tls.ConnectionState, command dto.PersonalSourceCommand, want int) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, dto.PersonalSourcePath, bytes.NewReader(body))
	r.TLS = tlsState
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("HTTP %d, want %d (%s)", w.Code, want, w.Body.String())
	}
	return w
}

func TestReconcilePersonalSourceValidatesPinAndClosedWire(t *testing.T) {
	requireDurableRevisionFS(t)
	s, a, pinned := newPersonalSourceServer(t, filepath.Join(t.TempDir(), "inbounds.json"))
	q := personalRequest(4, 90*time.Second)
	unverified := *pinned
	unverified.VerifiedChains = nil
	sendPersonalSource(t, s, nil, q, 403)
	sendPersonalSource(t, s, &unverified, q, 403)
	wrongLeaf := &x509.Certificate{Raw: []byte("different verified leaf")}
	wrongPin := &tls.ConnectionState{HandshakeComplete: true, PeerCertificates: []*x509.Certificate{wrongLeaf},
		VerifiedChains: [][]*x509.Certificate{{wrongLeaf}}}
	sendPersonalSource(t, s, wrongPin, q, 403)
	encoded, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(encoded)
	for _, body := range []string{
		`{"revision":4,` + raw[1:], raw + `{}`, strings.Replace(raw, `"revision":4`, `"Revision":4`, 1),
		strings.Replace(raw, `"revision":4`, `"revision":null`, 1), strings.Replace(raw, q.UserID, strings.ToUpper(q.UserID), 1),
		strings.Replace(raw, q.LocalIP, "::ffff:203.0.113.11", 1), strings.Replace(raw, q.LocalIP, "240.0.0.12", 1),
		strings.Replace(raw, q.LocalIP, "0.1.2.3", 1), strings.Replace(raw, q.LocalIP, "127.0.0.2", 1),
	} {
		r := httptest.NewRequest(http.MethodPost, dto.PersonalSourcePath, strings.NewReader(body))
		r.TLS = pinned
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("invalid wire HTTP %d, want 400", w.Code)
		}
	}
	sendPersonalSource(t, s, pinned, personalRequest(4, 121*time.Second), 400)
	sendPersonalSource(t, s, pinned, personalRequest(4, -time.Second), 409)
	if a.grants.Load()+a.withdrawals.Load() != 0 {
		t.Fatal("rejected input reached the adapter")
	}
	w := sendPersonalSource(t, s, pinned, q, 200)
	var ack dto.PersonalSourceAck
	var fields map[string]json.RawMessage
	if json.Unmarshal(w.Body.Bytes(), &ack) != nil || json.Unmarshal(w.Body.Bytes(), &fields) != nil || len(fields) != 7 ||
		!ack.OK || ack.UserID != q.UserID || ack.Revision != q.Revision || ack.BindingID != q.BindingID ||
		ack.LeaseID != q.LeaseID || ack.LeaseVersion != q.LeaseVersion || ack.ExpiresAt != q.ExpiresAt ||
		bytes.Contains(w.Body.Bytes(), []byte(q.LocalIP)) || bytes.Contains(w.Body.Bytes(), []byte(q.XrayUUID)) {
		t.Fatal("ACK differs from the approved wire fields")
	}
}

func TestReconcilePersonalSourceRejectsClosedProofAfterClockRollback(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	s, a, pin := newPersonalSourceServer(t, path)
	q := personalRequest(1, 30*time.Second)
	sendPersonalSource(t, s, pin, q, 200)
	// Simulate elapsed monotonic time while the signed wall expiry is
	// still in the future. Do not change the machine clock.
	active := s.personalSource.Load()
	if active == nil || !active.timer.Stop() {
		t.Fatal("expected a live personal source")
	}
	active.deadline = time.Now().Add(-time.Second)
	// Simulate a crash before the expiry callback writes Closed. The
	// second process sees the original row but has no live monotonic clock.
	crash, cold, crashPin := newPersonalSourceServer(t, path)
	late := q
	sendPersonalSource(t, crash, crashPin, late, 409)
	late.Revision++
	sendPersonalSource(t, crash, crashPin, late, 409)
	late.ExpiresAt--
	sendPersonalSource(t, crash, crashPin, late, 409)
	if cold.active.Load() {
		t.Fatal("restart before expiry journal write revived a stale proof")
	}
	s.expirePersonalSource(active)
	if a.active.Load() || s.personalSource.Load() != nil {
		t.Fatal("source survived expiry")
	}
	q.Revision++
	sendPersonalSource(t, s, pin, q, 409)
	boot, fresh, bootPin := newPersonalSourceServer(t, path)
	sendPersonalSource(t, boot, bootPin, q, 409)
	q.ExpiresAt--
	sendPersonalSource(t, boot, bootPin, q, 409)
	if fresh.active.Load() || a.active.Load() {
		t.Fatal("a later revision revived an expired source")
	}
	q.ExpiresAt += 10000
	sendPersonalSource(t, boot, bootPin, q, 200)
}

func TestReconcilePersonalSourceKeepsRevisionAcrossRenewalExpiryAndBoot(t *testing.T) {
	requireDurableRevisionFS(t)
	path := filepath.Join(t.TempDir(), "inbounds.json")
	s, a, pinned := newPersonalSourceServer(t, path)
	wantRevision(t, s, ordinaryPersonalFixture(), 200)
	initial := personalRequest(2, 450*time.Millisecond)
	sendPersonalSource(t, s, pinned, initial, 200)
	s.pushMu.RLock()
	older := s.personalSource.Load()
	s.pushMu.RUnlock()
	current := personalRequest(3, 2*time.Second)
	sendPersonalSource(t, s, pinned, current, 200)
	s.pushMu.RLock()
	deadline := s.personalSource.Load().deadline
	s.pushMu.RUnlock()
	sendPersonalSource(t, s, pinned, current, 200)
	s.pushMu.RLock()
	extended := s.personalSource.Load().deadline.After(deadline)
	s.pushMu.RUnlock()
	if extended {
		t.Fatal("an exact replay extended the lease")
	}
	s.expirePersonalSource(older)
	sendPersonalSource(t, s, pinned, initial, 409)
	changed := current
	changed.LocalIP = "10.77.0.11"
	sendPersonalSource(t, s, pinned, changed, 409)
	changed.Revision, changed.LeaseVersion = 4, 1
	sendPersonalSource(t, s, pinned, changed, 409)
	wantRevision(t, s, revisionRequest(4, true), 409)
	beforeExpiry, cold, _ := newPersonalSourceServer(t, path)
	sendPersonalSource(t, beforeExpiry, nil, current, 403)
	var oldRoster reconcileRequest
	if err := json.Unmarshal([]byte(ordinaryPersonalFixture()), &oldRoster); err != nil {
		t.Fatal(err)
	}
	var oldGrant dto.AddUserRequest
	if err := json.Unmarshal(oldRoster.Add, &oldGrant); err != nil {
		t.Fatal(err)
	}
	requirePersonalRosterRefused(t, s, a, oldGrant)
	if err := beforeExpiry.applyRosterUser(oldGrant, true); !errors.Is(err, errMembershipRevisionRequired) || cold.active.Load() || len(cold.added) != 0 {
		t.Fatal("a booted agent admitted the current personal subject from the ordinary stored roster")
	}
	if !a.active.Load() || a.withdrawals.Load() != 0 {
		t.Fatal("stale command or timer removed the renewal")
	}
	select {
	case <-a.withdrawn:
	case <-time.After(5 * time.Second):
		t.Fatal("expiry did not withdraw the source")
	}
	state := awaitClosedPersonalRevision(t, s, current.UserID)
	if a.active.Load() || a.withdrawals.Load() != 1 || state.Revision != current.Revision {
		t.Fatal("expiry did not close the live grant and durable revision exactly once")
	}
	boot, fresh, freshPin := newPersonalSourceServer(t, path)
	sendPersonalSource(t, boot, freshPin, current, 409)
	wantRevision(t, boot, revisionRequest(4, true), 409)
	if fresh.active.Load() || len(fresh.added) != 0 {
		t.Fatal("restart restored Direct or the expired source without a new proof")
	}
	freshProof := personalRequest(4, 30*time.Second)
	sendPersonalSource(t, boot, freshPin, freshProof, 200)
	wantRevision(t, boot, revisionRequest(5, false), 200)
	sendPersonalSource(t, boot, freshPin, freshProof, 409)
	requirePersonalRosterRefused(t, boot, fresh, oldGrant)
	if fresh.active.Load() {
		t.Fatal("normal higher-revision revocation left the source active")
	}
	data, err := os.ReadFile(filepath.Join(boot.revisions.dir, current.UserID))
	if err != nil || bytes.Contains(data, []byte(current.XrayUUID)) || bytes.Contains(data, []byte(current.LocalIP)) {
		t.Fatal("revision journal contains sensitive grant material")
	}
}

func TestReconcilePersonalSourceRefusesUnavailableBindingWithoutDirectFallback(t *testing.T) {
	requireDurableRevisionFS(t)
	for _, name := range []string{"unknown binding", "not Direct VLESS", "unassigned IP"} {
		t.Run(name, func(t *testing.T) {
			s, a, pinned := newPersonalSourceServer(t, filepath.Join(t.TempDir(), "inbounds.json"))
			wantRevision(t, s, ordinaryPersonalFixture(), 200)
			q := personalRequest(2, time.Minute)
			switch name {
			case "unknown binding":
				delete(s.accepted, personalBinding)
			case "not Direct VLESS":
				a.incompatible = true
			case "unassigned IP":
				a.refuse = true
			}
			sendPersonalSource(t, s, pinned, q, 503)
			sendPersonalSource(t, s, pinned, q, 409)
			wantRevision(t, s, revisionRequest(1, true), 409)
			if a.active.Load() || a.withdrawals.Load() != 1 || len(a.added) != 1 {
				t.Fatal("rejected transition granted access or did not withdraw old Direct")
			}
		})
	}
}
