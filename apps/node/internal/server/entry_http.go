package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type entryRequest struct {
	RequiredRosterEpoch json.RawMessage `json:"requiredRosterEpoch,omitempty"`
	requiredEpoch       string
	UserID              string              `json:"userId"`
	Revision            int64               `json:"revision"`
	Add                 *dto.AddUserRequest `json:"add"`
	Expected            string              `json:"expectedState"`
	Drawing             entryDrawing        `json:"drawing"`
	Digest              string              `json:"drawingDigest"`
}

func validEntryHash(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && strings.ToLower(s) == s
}
func entryConflict(w http.ResponseWriter) {
	writeError(w, 409, "ENTRY_STATE_CONFLICT", "entry drawing or revision changed")
}
func entryUnavailable(w http.ResponseWriter) {
	writeError(w, 503, "ENTRY_NOT_READY", "entry drawing is not confirmed")
}

func (s *Server) handleEntryState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "GET only")
		return
	}
	s.pushMu.RLock()
	defer s.pushMu.RUnlock()
	v, err := s.entryView()
	if err != nil {
		entryUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]any{"mode": v.drawing.Mode, "stateDigest": v.state})
}

// A roster recovery job needs an epoch even before Xray has rebuilt its users.
// The first accepted revision of each ownership interval distinguishes re-enrollment
// from an ACL edit or an equivalent push within that interval.
func (s *Server) handleEntryRosterEpoch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "GET only")
		return
	}
	s.pushMu.RLock()
	defer s.pushMu.RUnlock()
	epoch, owned, err := s.entryRoster()
	if err != nil {
		entryUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]any{"owned": owned, "epoch": epoch})
}

// Called with pushMu held through the read; the guarded write keeps the
// same lock through its receipt, so handback cannot interleave.
func (s *Server) entryRoster() (string, bool, error) {
	st, err := s.storedEntryOwner()
	if err != nil {
		return "", false, err
	}
	if s.revisions == nil || s.revisions.process == "" {
		return "", false, errors.New("unavailable process epoch")
	}
	var generation int64
	if st != nil {
		generation = st.Entry.Generation
		if st.Entry.Interrupted {
			return entryDigest(map[string]any{"process": s.revisions.process, "interrupted": st.Entry.Revision}), true, nil
		}
	}
	return entryDigest(map[string]any{"process": s.revisions.process, "generation": generation}), st != nil, nil
}

func (s *Server) handleReleaseEntry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(r.Body, 1)); n != 0 || err != nil {
		writeError(w, 400, "INVALID_BODY", "empty body required")
		return
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	s.confirmed.Store(nil)
	v, err := s.entryView()
	if err != nil {
		entryUnavailable(w)
		return
	}
	st := v.st
	if st.Entry == nil || st.Entry.Phase == "released" || r.Header.Get("If-Match") != "\""+v.state+"\"" {
		entryConflict(w)
		return
	}
	u, err := s.revisions.load(st.Entry.UserID)
	if err != nil || u.Revision < st.Entry.Revision || u.AppliedBy == "" || u.Revision == st.Entry.Revision && (u.Digest != st.Entry.Request || !strings.HasPrefix(u.AppliedBy, s.revisions.epoch+".")) {
		entryUnavailable(w)
		return
	}
	if st.Entry.Phase == "pending" {
		// The only surviving subject of a half-finished transition may since
		// have been removed. Require its newer durable absolute remove and a
		// full proof of the staged rules before handing back this empty entry.
		remove := sha256.Sum256([]byte("null"))
		_, _, confirmed := v.engine.EntryDrawingProof(v.fragments, v.drawing.Policy, false)
		if !confirmed || u.Revision <= st.Entry.Revision || u.Digest != hex.EncodeToString(remove[:]) || u.AppliedBy != s.revisions.epoch || u.AccountingOnly {
			entryUnavailable(w)
			return
		}
	}
	next := *st.Entry
	if next.Watched {
		entryConflict(w)
		return
	}
	next.Phase = "released"
	st.Entry = &next
	if err := writeStored(s.cfg.InboundsStorePath, st); err != nil {
		entryUnavailable(w)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (q *entryRequest) valid() bool {
	if q.RequiredRosterEpoch != nil && (json.Unmarshal(q.RequiredRosterEpoch, &q.requiredEpoch) != nil || !validEntryHash(q.requiredEpoch)) {
		return false
	}
	q.UserID = strings.ToLower(q.UserID)
	if !revisionUserID.MatchString(q.UserID) || q.Revision <= 0 || !validEntryHash(q.Expected) ||
		!validEntryHash(q.Drawing.BaseDigest) || !validEntryHash(q.Digest) || q.Digest != entryDigest(q.Drawing) ||
		len(q.Drawing.Policy) == 0 || len(q.Drawing.RoutingRules) == 0 || q.Add == nil ||
		!strings.EqualFold(q.Add.UserID, q.UserID) || q.Add.InboundIDs == nil || len(*q.Add.InboundIDs) == 0 {
		return false
	}
	q.Add.UserID = q.UserID
	ids := *q.Add.InboundIDs
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || strings.Contains(id, ",") {
			return false
		}
	}
	slices.Sort(ids)
	*q.Add.InboundIDs = slices.Compact(ids)
	return true
}

func (s *Server) handleEntryUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	var q entryRequest
	err := readStrictJSON(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes), &q)
	if err != nil || !q.valid() {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeError(w, 413, "BODY_TOO_LARGE", "request exceeds limit")
		} else {
			writeError(w, 400, "INVALID_BODY", "invalid entry reconciliation")
		}
		return
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	if !s.requireAWGProof(w, r, q.Add) {
		return
	}
	s.confirmed.Store(nil)
	if q.requiredEpoch != "" {
		epoch, owned, err := s.entryRoster()
		if err != nil {
			entryUnavailable(w)
			return
		}
		if !owned || epoch != q.requiredEpoch {
			entryConflict(w)
			return
		}
	}
	store := s.revisions
	if store == nil || store.prepare() != nil {
		entryUnavailable(w)
		return
	}
	// Like /reconcileUser, lock the drawing before the per-user record.
	unlock, err := store.lock(q.UserID)
	if err != nil {
		entryUnavailable(w)
		return
	}
	defer unlock()
	v, err := s.entryView()
	if err != nil {
		entryUnavailable(w)
		return
	}
	user, err := store.load(q.UserID)
	if err != nil {
		entryUnavailable(w)
		return
	}
	if user.PersonalSource != nil {
		entryConflict(w)
		return
	}
	watch, watched := w.(*profileResponse)
	_, hasProfiles := q.Drawing.withoutProfiles()
	if watched && !hasProfiles {
		entryConflict(w)
		return
	}
	signature := entryDigest(map[string]any{"userId": q.UserID, "add": q.Add, "drawingDigest": q.Digest})
	fence := v.st.Entry
	if hasProfiles && !watched || fence != nil && fence.Interrupted && q.Revision <= fence.Revision {
		entryConflict(w)
		return
	}
	if user.Revision > q.Revision || user.Revision == q.Revision && user.Digest != signature ||
		fence != nil && (fence.Revision > q.Revision || fence.Revision == q.Revision && (fence.Request != signature || fence.Phase == "released")) ||
		q.Drawing.Mode != v.drawing.Mode || q.Drawing.BaseDigest != v.drawing.BaseDigest {
		entryConflict(w)
		return
	}
	if !q.Drawing.closes(v.drawing) {
		entryConflict(w)
		return
	}
	var policy dto.NodePolicy
	if json.Unmarshal(q.Drawing.Policy, &policy) != nil {
		entryConflict(w)
		return
	}
	for _, rule := range policy.Rules {
		if rule.Action.Kind == dto.PolicyActionCascade && len(rule.Action.Users) == 0 {
			entryConflict(w)
			return
		}
	}
	access := s.revisionAccess(q.UserID, q.Add)
	if ids := access.grants[v.engine]; (len(ids) > 0 && !v.engine.ServesEntryVLESS(ids)) || !access.ready() || s.sharedSecretAccess() {
		entryUnavailable(w)
		return
	}
	ack := func() {
		if watched {
			watch.revision = q.Revision
			s.replaceProfileWatch(watch, v.engine)
		} else {
			s.replaceProfileWatch(nil, nil)
		}
		if !s.markAWGReceipt(w, r, q.Add) {
			return
		}
		if watched {
			watch.acknowledged = true
		}
		writeJSON(w, 200, map[string]any{"ok": true, "userId": q.UserID, "revision": q.Revision, "drawingDigest": q.Digest})
	}
	if fence != nil && fence.Revision == q.Revision && fence.Phase == "active" && user.Revision == q.Revision &&
		user.AppliedBy == store.epoch+"."+v.state && entryDigest(v.drawing) == q.Digest {
		if !s.receiptReady(access) {
			user.AppliedBy = ""
			_ = store.save(q.UserID, user)
			entryUnavailable(w)
			return
		}
		if err := syncRevisionDirectory(store.dir); err != nil {
			entryUnavailable(w)
			return
		}
		ack()
		return
	}
	if v.state != q.Expected {
		entryConflict(w)
		return
	}

	next, raw, err := v.candidate(q.Drawing)
	if err != nil {
		entryUnavailable(w)
		return
	}
	generation := q.Revision
	if fence != nil && fence.Phase != "released" {
		generation = fence.Generation
	}
	next.Entry = &entryFence{Watched: watched, Generation: generation, UserID: q.UserID, Revision: q.Revision, Request: signature, Phase: "pending"}
	u := userRevision{Revision: q.Revision, Digest: signature}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pushTimeout)
	defer cancel()
	// A failed validation also withdraws this subject. Fence the previous
	// per-user receipt before that first possible effect.
	if err = store.save(q.UserID, u); err != nil {
		entryUnavailable(w)
		return
	}
	stage := func() error {
		if err := writeStored(s.cfg.InboundsStorePath, next); err != nil {
			return err
		}
		if watched {
			// From this point the candidate may become live even if a later
			// user update or durable receipt fails. Arm before rendering it.
			watch.revision = q.Revision
			s.replaceProfileWatch(watch, v.engine)
		}
		return nil
	}
	_, _, already := v.engine.EntryDrawingProof(raw, q.Drawing.Policy, false)
	if already && q.Digest == entryDigest(v.drawing) {
		err = stage()
	} else {
		err = v.engine.ApplyEntryDrawing(ctx, raw, q.Drawing.Policy, stage)
	}
	recovering := user.Revision != 0 && user.AppliedBy == "" || store.syncedEpoch.Load() != store.epoch
	protect := func() {
		// A failed directory fsync may have exposed the receipt rename. The
		// protective revoke below invalidates even that apparent success.
		store.resetEpoch()
		_ = s.setRevisionUser(s.revisionAccess(q.UserID, nil), true)
		s.checkProfileOwner(ctx, v.engine)
		entryUnavailable(w)
	}
	if err != nil {
		protect()
		return
	}
	if _, _, taken := v.engine.EntryDrawingProof(raw, q.Drawing.Policy, false); !taken || !s.setRevisionUser(access, recovering) {
		protect()
		return
	}
	if recovering {
		store.syncedEpoch.Store(store.epoch)
	}
	next.Entry.Phase = "active"
	if err = writeStored(s.cfg.InboundsStorePath, next); err != nil {
		protect()
		return
	}
	after, err := s.entryView()
	if err != nil || entryDigest(after.drawing) != q.Digest {
		protect()
		return
	}
	u.AppliedBy = store.epoch + "." + after.state
	if err = store.save(q.UserID, u); err != nil {
		protect()
		return
	}
	ack()
}

// Consulted under pushMu. A missing store is a new legacy installation, while
// unreadable state cannot prove that an enrolled writer was released.
func (s *Server) storedEntryOwner() (*storeFile, error) {
	st, err := s.readEntryPush()
	if err != nil || st == nil || st.Entry == nil || st.Entry.Phase == "released" {
		return nil, err
	}
	return st, nil
}

func (s *Server) readEntryPush() (*storeFile, error) {
	if s.cfg.InboundsStorePath == "" {
		return nil, nil
	}
	st, err := readStored(s.cfg.InboundsStorePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if st.Entry == nil {
		return &st, nil
	}
	f := st.Entry
	if !f.valid() {
		return nil, errors.New("invalid entry fence")
	}
	switch f.Phase {
	case "released", "pending", "active":
		return &st, nil
	default:
		return nil, errors.New("invalid entry fence phase")
	}
}

func (s *Server) legacyUsers(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.pushMu.RLock()
		defer s.pushMu.RUnlock()
		owned, err := s.storedEntryOwner()
		if err != nil {
			entryUnavailable(w)
			return
		}
		if owned != nil {
			entryConflict(w)
			return
		}
		s.confirmed.Store(nil)
		next(w, r)
	}
}

func (s *Server) allowEntryPush(w http.ResponseWriter, req dto.ApplyInboundsRequest) (ownedDrawing, allowed bool) {
	owned, err := s.readEntryPush()
	if err != nil {
		entryUnavailable(w)
		return false, false
	}
	if owned == nil {
		return false, true
	}
	if owned.Entry == nil || owned.Entry.Phase == "released" {
		if !preservesEntryTags(owned.ApplyInboundsRequest, req) {
			entryConflict(w)
			return false, false
		}
		return false, true
	}
	// Every serving engine must remain compatible. A change to the inbound set,
	// its transport or credentials requires an explicit handback first.
	if entryDigest(req.Inbounds) != entryDigest(owned.Inbounds) {
		entryConflict(w)
		return true, false
	}
	v, err := s.entryView()
	if err != nil || owned.Entry.Phase != "active" {
		entryUnavailable(w)
		return true, false
	}
	draw, _, err := drawingFromStore(storeFile{ApplyInboundsRequest: req}, coreKey(v.engine), v.drawing.Mode)
	if err != nil || entryDigest(draw) != entryDigest(v.drawing) {
		entryConflict(w)
		return true, false
	}
	return true, true
}
