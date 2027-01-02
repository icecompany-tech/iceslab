package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const personalSourceMaxTTL = 120 * time.Second

var errPersonalSourceBody = errors.New("invalid personal source command")

type personalSourceAdapter interface {
	core.CoreAdapter
	Installed() bool
	PersonalSourceIdentityMatches(core.User) bool
	ServesPersonalSource(string) bool
	AddUserOnSource(core.User, string, string) error
	WithdrawPersonalSource(core.User) error
}

type leasedPersonalSourceAdapter interface {
	personalSourceAdapter
	AddUserOnSourceLease(core.User, string, string, int64, time.Time) error
	ExpirePersonalSourceLease(string, int64) error
}

type activePersonalSource struct {
	adapter  leasedPersonalSourceAdapter
	user     core.User
	revision int64
	deadline time.Time
	timer    *time.Timer
}

type personalSourceRegistry struct {
	mu     sync.Mutex
	byUser map[string]*activePersonalSource
}

func (r *personalSourceRegistry) current(id string) *activePersonalSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byUser[id]
}

func (r *personalSourceRegistry) install(lease *activePersonalSource, expire func(*activePersonalSource)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if previous := r.byUser[lease.user.UserID]; previous != nil {
		previous.timer.Stop()
	}
	if r.byUser == nil {
		r.byUser = make(map[string]*activePersonalSource)
	}
	r.byUser[lease.user.UserID] = lease
	lease.timer = time.AfterFunc(time.Until(lease.deadline), func() { expire(lease) })
}

func (r *personalSourceRegistry) remove(id string, expected *activePersonalSource) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.byUser[id]
	if current == nil || expected != nil && current != expected {
		return false
	}
	current.timer.Stop()
	delete(r.byUser, id)
	return true
}

type personalSourceError struct {
	status       int
	code, detail string
}

func canonicalPersonalUUID(raw string) bool {
	id, err := uuid.Parse(raw)
	return err == nil && id != uuid.Nil && id.String() == raw
}

func readPersonalSource(r io.Reader) (dto.PersonalSourceCommand, error) {
	var q dto.PersonalSourceCommand
	d := json.NewDecoder(r)
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return q, errors.Join(errPersonalSourceBody, err)
	}
	fields := map[string]any{
		"userId": &q.UserID, "revision": &q.Revision, "bindingId": &q.BindingID,
		"xrayUuid": &q.XrayUUID, "localIp": &q.LocalIP, "leaseId": &q.LeaseID,
		"leaseVersion": &q.LeaseVersion, "expiresAt": &q.ExpiresAt,
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return q, err
		}
		name, ok := key.(string)
		if !ok || fields[name] == nil {
			return q, errPersonalSourceBody
		}
		if err := d.Decode(fields[name]); err != nil {
			return q, err
		}
		delete(fields, name)
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || len(fields) != 0 {
		return q, errors.Join(errPersonalSourceBody, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return q, errors.Join(errPersonalSourceBody, err)
	}
	_, validIP := dto.ParsePersonalSourceIPv4(q.LocalIP)
	if !canonicalPersonalUUID(q.UserID) || !canonicalPersonalUUID(q.BindingID) ||
		!canonicalPersonalUUID(q.XrayUUID) || !canonicalPersonalUUID(q.LeaseID) || !validIP ||
		q.Revision <= 0 || q.LeaseVersion <= 0 || q.ExpiresAt <= 0 {
		return q, errPersonalSourceBody
	}
	return q, nil
}

func personalSourceDigest(q dto.PersonalSourceCommand) string {
	body, _ := json.Marshal(q)
	sum := sha256.Sum256(append([]byte("personal-source-v1\x00"), body...))
	return hex.EncodeToString(sum[:])
}

func (s *Server) handleReconcilePersonalSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
		writeError(w, 403, "PANEL_REQUIRED", "verified panel client required")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeError(w, 400, "INVALID_QUERY", "query parameters are not accepted")
		return
	}
	q, err := readPersonalSource(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeError(w, 413, "BODY_TOO_LARGE", "request exceeds limit")
			return
		}
		writeError(w, 400, "INVALID_BODY", "invalid personal source command")
		return
	}
	if problem := s.reconcilePersonalSource(q); problem != nil {
		writeError(w, problem.status, problem.code, problem.detail)
		return
	}
	writeJSON(w, http.StatusOK, dto.PersonalSourceAck{OK: true, UserID: q.UserID, Revision: q.Revision,
		BindingID: q.BindingID, LeaseID: q.LeaseID, LeaseVersion: q.LeaseVersion, ExpiresAt: q.ExpiresAt})
}

func (s *Server) reconcilePersonalSource(q dto.PersonalSourceCommand) *personalSourceError {
	// Commands serialize with normal reconciliation and ownership changes.
	// The process deadline is independent of both this lock and the journal.
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	store := s.revisions
	if err := store.prepare(); err != nil {
		return personalSourceStoreError()
	}
	unlock, err := store.lock(q.UserID)
	if err != nil {
		return personalSourceStoreError()
	}
	defer unlock()
	current, err := store.load(q.UserID)
	if err != nil {
		return personalSourceStoreError()
	}
	digest := personalSourceDigest(q)
	if q.Revision < current.Revision || current.PersonalSource != nil &&
		current.PersonalSource.LeaseID == q.LeaseID && q.LeaseVersion < current.PersonalSource.LeaseVersion {
		return &personalSourceError{409, "STALE_REVISION", "a newer revision or lease version has been accepted"}
	}
	if q.Revision == current.Revision && digest != current.Digest {
		return &personalSourceError{409, "REVISION_CONFLICT", "different desired state at the same revision"}
	}
	now := time.Now()
	remaining := time.UnixMilli(q.ExpiresAt).Sub(now)
	desiredDeadline := now.Add(remaining)
	active := s.personalSource.current(q.UserID)
	// An unchanged Unix expiry must not buy extra time after a wall-clock
	// adjustment, even if the panel has issued a newer command revision.
	if active != nil && active.deadline.UnixMilli() == q.ExpiresAt && active.deadline.Before(desiredDeadline) {
		desiredDeadline = active.deadline
	}
	// Expiry clears the user's slot before its journal write can acquire
	// this user lock. Neither that interval nor a completed close permits
	// another revision to revive the same expired proof after clock rollback.
	// A crash can also leave an open journal row with no process and no
	// monotonic deadline. Only a live matching grant can reuse that proof.
	previous := current.PersonalSource
	live := current.AppliedBy == store.epoch && active != nil &&
		active.revision == current.Revision && now.Before(active.deadline)
	if previous != nil && previous.LeaseID == q.LeaseID && previous.LeaseVersion == q.LeaseVersion &&
		q.ExpiresAt <= previous.ExpiresAt && (previous.Closed || !live) {
		return &personalSourceError{409, "PERSONAL_SOURCE_EXPIRED", "a fresh personal source proof is required"}
	}
	if !now.Before(desiredDeadline) || q.Revision == current.Revision && current.PersonalSource != nil && current.PersonalSource.Closed {
		return &personalSourceError{409, "PERSONAL_SOURCE_EXPIRED", "personal source proof has expired or was closed"}
	}
	if remaining > personalSourceMaxTTL {
		return &personalSourceError{400, "INVALID_EXPIRY", "personal source validity exceeds 120 seconds"}
	}
	user := core.User{UserID: q.UserID, XrayUUID: q.XrayUUID}
	for _, a := range s.cfg.Adapters {
		if x, ok := a.(personalSourceAdapter); ok && !x.PersonalSourceIdentityMatches(user) {
			return &personalSourceError{409, "PERSONAL_SOURCE_IDENTITY_CONFLICT", "personal source credential differs from the current user"}
		}
	}
	owned, err := s.storedEntryOwner()
	if err != nil {
		return &personalSourceError{503, "ENTRY_DRAWING_UNAVAILABLE", "cannot verify entry ownership"}
	}
	if owned != nil {
		return &personalSourceError{409, "ENTRY_DRAWING_CONFLICT", "the entry drawing owns this node"}
	}
	bindings, ok := personalBindingHistory(current.PersonalSource, q.BindingID)
	if !ok {
		return &personalSourceError{409, "PERSONAL_SOURCE_HISTORY_FULL", "cannot record another personal binding"}
	}
	next := userRevision{Revision: q.Revision, Digest: digest, PersonalSource: &personalSourceRevision{
		LeaseID: q.LeaseID, LeaseVersion: q.LeaseVersion, ExpiresAt: q.ExpiresAt, Bindings: bindings,
	}}
	if err := store.save(q.UserID, next); err != nil {
		return personalSourceStoreError()
	}
	s.confirmed.Store(nil)
	// From here old ordinary access is no longer an acceptable result, even
	// if the selected binding disappeared or the adapter refuses the source.
	x, _ := s.accepted[q.BindingID].(leasedPersonalSourceAdapter)
	if !s.applyPersonalSource(x, user, q, desiredDeadline) {
		s.closePersonalSourceLocked(user, next)
		return &personalSourceError{503, "PERSONAL_SOURCE_UNAVAILABLE", "personal source could not be applied"}
	}
	next.AppliedBy = store.epoch
	if err := store.save(q.UserID, next); err != nil {
		s.closePersonalSourceLocked(user, next)
		return personalSourceStoreError()
	}
	if time.Until(desiredDeadline) <= 0 {
		s.closePersonalSourceLocked(user, next)
		return &personalSourceError{409, "PERSONAL_SOURCE_EXPIRED", "personal source proof has expired"}
	}
	s.personalSource.install(&activePersonalSource{adapter: x, user: user, revision: q.Revision, deadline: desiredDeadline}, s.expirePersonalSource)
	return nil
}

func personalSourceStoreError() *personalSourceError {
	return &personalSourceError{503, "REVISION_STORE_UNAVAILABLE", "cannot persist node revision"}
}

func (s *Server) applyPersonalSource(x leasedPersonalSourceAdapter, user core.User, q dto.PersonalSourceCommand, deadline time.Time) bool {
	if x == nil || x.Name() != "xray" || x.Engine() != "xray" || !x.Installed() ||
		!x.ServesPersonalSource(q.BindingID) || s.sharedSecretAccess() {
		return false
	}
	for _, a := range s.cfg.Adapters {
		if a != x && !core.IsAbsent(a) && setAdapterUserAccess(a, user, nil, false) != nil {
			return false
		}
	}
	return time.Until(deadline) > 0 && s.canProveAWG(nil) &&
		x.AddUserOnSourceLease(user, q.BindingID, q.LocalIP, q.Revision, deadline) == nil && x.Healthy()
}

// The Xray child and its supervisor are already bounded by this deadline.
// Cleanup may wait for a rendering operation but never needs the push lock.
func (s *Server) expirePersonalSource(lease *activePersonalSource) {
	if time.Until(lease.deadline) > 0 || !s.personalSource.remove(lease.user.UserID, lease) {
		return
	}
	s.confirmed.Store(nil)
	if err := lease.adapter.ExpirePersonalSourceLease(lease.user.UserID, lease.revision); err != nil {
		s.logger.Error("personal source withdrawal required stopping the Xray process")
	}
	store := s.revisions
	unlock, err := store.lock(lease.user.UserID)
	if err != nil {
		s.logger.Error("cannot persist personal source expiry")
		return
	}
	defer unlock()
	state, err := store.load(lease.user.UserID)
	if err != nil {
		s.logger.Error("cannot read revision during personal source expiry")
		return
	}
	if state.Revision == lease.revision && state.PersonalSource != nil {
		s.saveClosedPersonalSource(lease.user.UserID, state)
	}
}

func (s *Server) closePersonalSourceLocked(user core.User, state userRevision) {
	s.forgetPersonalSourceLocked(user.UserID)
	for _, a := range s.cfg.Adapters {
		if core.IsAbsent(a) {
			continue
		}
		var err error
		if x, ok := a.(personalSourceAdapter); ok {
			err = x.WithdrawPersonalSource(user)
		} else {
			err = setAdapterUserAccess(a, user, nil, false)
		}
		if err != nil {
			s.logger.Error("personal source grant could not confirm withdrawal", "core", a.Name())
		}
	}
	s.saveClosedPersonalSource(user.UserID, state)
}

func (s *Server) forgetPersonalSourceLocked(id string) {
	s.personalSource.remove(id, nil)
}

func (s *Server) saveClosedPersonalSource(id string, state userRevision) {
	state.PersonalSource.Closed = true
	state.AppliedBy = ""
	if err := s.revisions.save(id, state); err != nil {
		s.logger.Error("cannot persist closed personal source revision")
	}
}
