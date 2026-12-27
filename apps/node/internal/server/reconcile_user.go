package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

var revisionUserID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type reconcileRequest struct {
	UserID   string          `json:"userId"`
	Revision int64           `json:"revision"`
	Add      json.RawMessage `json:"add,omitempty"`
}

func readStrictJSON(r io.Reader, dst any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return errors.New("trailing JSON")
	}
	return nil
}

func (s *Server) handleReconcileUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	var req reconcileRequest
	if err := readStrictJSON(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes), &req); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			writeError(w, 413, "BODY_TOO_LARGE", "request exceeds limit")
			return
		}
		writeError(w, 400, "INVALID_BODY", "invalid reconcile request")
		return
	}
	req.UserID = strings.ToLower(req.UserID)
	if !revisionUserID.MatchString(req.UserID) || req.Revision <= 0 {
		writeError(w, 400, "INVALID_BODY", "expected UUID and positive revision")
		return
	}
	var add *dto.AddUserRequest
	if req.Add != nil {
		add = new(dto.AddUserRequest)
		if err := readStrictJSON(bytes.NewReader(req.Add), add); err != nil || !normalizeRevisionGrant(add, req.UserID) {
			writeError(w, 400, "INVALID_BODY", "expected matching user and nonempty inboundIds")
			return
		}
	}
	digest := revisionGrantDigest(add)
	// Both reconcile handlers lock node ownership before the per-user file.
	s.pushMu.RLock()
	defer s.pushMu.RUnlock()
	s.confirmed.Store(nil)
	if !s.requireAWGProof(w, r, add) {
		return
	}
	store := s.revisions
	stateFailure := func() { writeError(w, 503, "REVISION_STORE_UNAVAILABLE", "cannot persist node revision") }
	if err := store.prepare(); err != nil {
		stateFailure()
		return
	}
	unlock, err := store.lock(req.UserID)
	if err != nil {
		stateFailure()
		return
	}
	defer unlock()
	current, err := store.load(req.UserID)
	if err != nil {
		stateFailure()
		return
	}
	if req.Revision < current.Revision {
		writeError(w, 409, "STALE_REVISION", "a newer revision has been accepted")
		return
	}
	if req.Revision == current.Revision && digest != current.Digest {
		writeError(w, 409, "REVISION_CONFLICT", "different desired state at the same revision")
		return
	}
	if add != nil && !current.PersonalSource.permitsOrdinary(*add.InboundIDs, req.Revision) {
		writeError(w, 409, "PERSONAL_SOURCE_REQUIRES_REVOCATION", "ordinary access requires a confirmed release and different bindings")
		return
	}
	if add != nil {
		owned, err := s.storedEntryOwner()
		if err != nil {
			entryUnavailable(w)
			return
		}
		if owned != nil {
			entryConflict(w)
			return
		}
	}
	accountingOnly := s.sharedSecretAccess()
	access := s.revisionAccess(req.UserID, add)
	if add != nil && current.PersonalSource != nil && !access.complete {
		writeError(w, 409, "PERSONAL_SOURCE_BINDINGS_UNAVAILABLE", "all alternate bindings must be accepted")
		return
	}
	if err := s.applyUserRevision(access, current, req.Revision, digest, accountingOnly); err != nil {
		if errors.Is(err, errRevisionStoreUnavailable) {
			stateFailure()
		} else {
			writeError(w, 503, "ADAPTER_FAILED", err.Error())
		}
		return
	}
	if add == nil && current.PersonalSource != nil {
		s.forgetPersonalSourceLocked(req.UserID)
	}
	if accountingOnly {
		writeError(w, http.StatusNotImplemented, "ACCOUNTING_ONLY", "MTProto membership is accounting only; the inbound uses a shared secret")
		return
	}
	provedAWG := s.canProveAWG(add)
	if !markAWGReceipt(w, r, add, provedAWG) {
		return
	}
	if add == nil && current.PersonalSource != nil && current.PersonalSource.RevokedAt != req.Revision {
		if !provedAWG {
			writeError(w, 503, "AWG_CHECK_UNAVAILABLE", "cannot confirm WireGuard state after personal source release")
			return
		}
		confirmed, err := store.load(req.UserID)
		if err != nil || confirmed.PersonalSource == nil || confirmed.Revision != req.Revision ||
			confirmed.Digest != digest || confirmed.AppliedBy != store.epoch {
			w.Header().Del(awgReceiptHeader)
			stateFailure()
			return
		}
		confirmed.PersonalSource.RevokedAt = req.Revision
		if err := store.save(req.UserID, confirmed); err != nil {
			w.Header().Del(awgReceiptHeader)
			stateFailure()
			return
		}
	}
	writeJSON(w, 200, struct {
		OK       bool   `json:"ok"`
		UserID   string `json:"userId"`
		Revision int64  `json:"revision"`
	}{true, req.UserID, req.Revision})
}

func normalizeRevisionGrant(add *dto.AddUserRequest, userID string) bool {
	if !strings.EqualFold(add.UserID, userID) || add.InboundIDs == nil || len(*add.InboundIDs) == 0 {
		return false
	}
	ids := slices.Clone(*add.InboundIDs)
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || strings.Contains(id, ",") {
			return false
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	add.UserID, add.InboundIDs = userID, &ids
	return true
}

func revisionGrantDigest(add *dto.AddUserRequest) string {
	// Order and repetition in the normalized scope do not change the grant.
	data, _ := json.Marshal(add)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var errRevisionStoreUnavailable = errors.New("REVISION_STORE_UNAVAILABLE")

// Called with pushMu and the subject's revision lock held. An exact full-roster
// restore uses the same durable apply and live checks as normal reconciliation.
func (s *Server) applyUserRevision(access revisionAccess, current userRevision, revision int64, digest string, accountingOnly bool) error {
	store := s.revisions
	id := access.user.UserID
	// An unrepresentable scope must take the normal apply path so any old
	// whole-core grant is removed even if the ledger still has a receipt.
	applied := access.complete && current.Revision == revision &&
		current.AppliedBy == store.epoch && current.AccountingOnly == accountingOnly
	if applied && !s.receiptReady(access) {
		// A stopped core can lose live membership without a binding push. Mark
		// the receipt pending so the next attempt repairs it before confirming.
		current.AppliedBy = ""
		if err := store.save(id, current); err != nil {
			return errRevisionStoreUnavailable
		}
		return errors.New("requested inbounds are unavailable")
	}
	if !applied {
		// The initial transition may follow a legacy failure that already
		// updated the process cache. Require repair on first contact as well.
		pending := current.Revision != 0 && current.AppliedBy == ""
		recovering := pending || store.syncedEpoch.Load() != store.epoch
		next := userRevision{Revision: revision, Digest: digest}
		if current.PersonalSource != nil {
			closed := *current.PersonalSource
			closed.Closed = true
			next.PersonalSource = &closed
		}
		if err := store.save(id, next); err != nil {
			return errRevisionStoreUnavailable
		}
		access.personalSource = current.PersonalSource
		if !s.setRevisionUser(access, recovering) {
			return errors.New("desired state was not applied to all requested inbounds")
		}
		if recovering {
			store.syncedEpoch.Store(store.epoch)
		}
		next.AccountingOnly = accountingOnly
		next.AppliedBy = store.epoch
		if err := store.save(id, next); err != nil {
			return errRevisionStoreUnavailable
		}
	} else if err := syncRevisionDirectory(store.dir); err != nil {
		// An earlier atomic rename might have succeeded while the final
		// directory fsync failed. Never turn that result into a durable ACK.
		return errRevisionStoreUnavailable
	}
	return nil
}

// An unsuccessful application can change a core's cache before IO fails.
// On recovery the adapter must install that cache again even when the next
// AddUser/RemoveUser regards its in-memory change as a no-op.
type userStateResyncer interface{ SyncUserState(userID string) error }

// sing-box's legacy user changes return before their batch restarts the
// process. The revisioned call takes an explicitly synchronous path.
type synchronousUserAdapter interface {
	SetUserAccess(user core.User, inboundIDs []string, recover bool) error
}

type revisionAccess struct {
	user           core.User
	grants         map[core.CoreAdapter][]string
	complete       bool
	personalSource *personalSourceRevision
}

// The push lock protects both accepted and owners through the receipt. All
// requested IDs must be accepted, and each adapter must support its subset.
func (s *Server) revisionAccess(id string, add *dto.AddUserRequest) revisionAccess {
	access := revisionAccess{user: core.User{UserID: id}, complete: true}
	if add == nil {
		return access
	}
	access.user = asCoreUser(*add)
	access.grants = make(map[core.CoreAdapter][]string)
	for _, inbound := range *add.InboundIDs {
		a := s.accepted[inbound]
		if a == nil {
			access.complete = false
			continue
		}
		access.grants[a] = append(access.grants[a], inbound)
	}
	for a, ids := range access.grants {
		// Healthy can describe an auth callback even when no proxy binary
		// is installed. MTProto is handled separately as accounting-only.
		installation, reports := a.(core.Installable)
		missing := a.Name() != "mtproto" && reports && !installation.Installed()
		if missing || !grantHasCredentials(a.Name(), access.user) || !s.supportsGrant(a, len(ids)) {
			// Remove any earlier grant on this adapter. Other adapters still
			// receive the part of the desired state that they can enforce.
			delete(access.grants, a)
			access.complete = false
		}
	}
	return access
}

func (s *Server) supportsGrant(a core.CoreAdapter, selected int) bool {
	if _, scoped := a.(core.ScopedUserAdder); scoped {
		return true
	}
	total := 0
	for _, owner := range s.owners {
		if owner == a {
			total++
		}
	}
	// Whole-core membership is safe only for the complete set. Multiple
	// successful ApplyInbound calls on a single-listener core can replace
	// each other. InboundReconciler is the contract for retaining several.
	_, multi := a.(core.InboundReconciler)
	return selected == total && (total == 1 || multi)
}

// The aggregate health of a multi-generation adapter cannot prove one user's
// exact scope. Such an adapter confirms its running table on application and
// again when a cached receipt is about to be returned.
type userAccessVerifier interface {
	synchronousUserAdapter
	UserAccessMatches(core.User, []string) bool
}

const awgReceiptHeader = "X-IceSlab-AWG-Check"

type awgPeerVerifier interface {
	userAccessVerifier
	CoversAWGSelection(ids []string, want1, want3 bool) bool
}

// A missing CLI can leave live peers and boot-time configuration behind.
func (s *Server) canProveAWG(add *dto.AddUserRequest) bool {
	want1 := add != nil && add.Credentials.AmneziaWGAllowedIP != ""
	want3 := add != nil && add.Credentials.AmneziaWGAllowedIP3 != ""
	found := false
	for _, a := range s.cfg.Adapters {
		if a.Name() != "amneziawg" || core.IsAbsent(a) {
			continue
		}
		var selected []string
		if add != nil {
			for _, id := range *add.InboundIDs {
				if s.accepted[id] == a {
					selected = append(selected, id)
				}
			}
		}
		verifier, ok := a.(awgPeerVerifier)
		if !ok || !verifier.CoversAWGSelection(selected, want1, want3) {
			return false
		}
		found = true
	}
	if found {
		return true
	}
	if want1 || want3 {
		return false
	}
	return s.cfg.AWGAbsent != nil && s.cfg.AWGAbsent()
}

func requiresAWGProof(r *http.Request, add *dto.AddUserRequest) bool {
	return strings.HasPrefix(r.URL.Path, "/v2/") || add != nil &&
		(add.Credentials.AmneziaWGAllowedIP != "" || add.Credentials.AmneziaWGAllowedIP3 != "")
}

// The versioned route and any positive AWG request must prove their scope
// before taking ownership of a revision.
func (s *Server) requireAWGProof(w http.ResponseWriter, r *http.Request, add *dto.AddUserRequest) bool {
	if requiresAWGProof(r, add) && !s.canProveAWG(add) {
		writeError(w, 503, "AWG_CHECK_UNAVAILABLE", "cannot confirm WireGuard state")
		return false
	}
	return true
}

// Called only after every adapter applied or rechecked the revision and the
// receipt is durable. Recheck an absent device as the configuration can change.
func (s *Server) markAWGReceipt(w http.ResponseWriter, r *http.Request, add *dto.AddUserRequest) bool {
	return markAWGReceipt(w, r, add, s.canProveAWG(add))
}

func markAWGReceipt(w http.ResponseWriter, r *http.Request, add *dto.AddUserRequest, proved bool) bool {
	if proved {
		w.Header().Set(awgReceiptHeader, "1")
	} else if requiresAWGProof(r, add) {
		writeError(w, 503, "AWG_CHECK_UNAVAILABLE", "cannot confirm WireGuard state")
		return false
	}
	return true
}

func (s *Server) receiptReady(access revisionAccess) bool {
	if !access.ready() {
		return false
	}
	for _, a := range s.cfg.Adapters {
		if v, ok := a.(userAccessVerifier); ok && !v.UserAccessMatches(access.user, access.grants[a]) {
			return false
		}
	}
	return true
}

func (access revisionAccess) ready() bool {
	if !access.complete {
		return false
	}
	for a := range access.grants {
		if _, exact := a.(userAccessVerifier); exact {
			continue
		}
		if a.Name() != "mtproto" && !a.Healthy() {
			return false
		}
	}
	return true
}

func (s *Server) setRevisionUser(access revisionAccess, recover bool) bool {
	user := access.user
	ok := true
	for _, a := range s.cfg.Adapters {
		ids := access.grants[a]
		if err := setReleasedUserAccess(a, user, ids, recover, access.personalSource); err != nil {
			ok = false
		}
	}
	return ok && access.ready()
}

type releasedPersonalSourceAdder interface {
	AddUserOnAfterPersonalSource(core.User, []string, []string) error
}

func setReleasedUserAccess(a core.CoreAdapter, user core.User, ids []string, recover bool, personal *personalSourceRevision) error {
	if personal == nil || len(ids) == 0 || a.Name() != "xray" || a.Engine() != "xray" {
		return setAdapterUserAccess(a, user, ids, recover)
	}
	adder, ok := a.(releasedPersonalSourceAdder)
	if !ok {
		return errMembershipRevisionRequired
	}
	if err := adder.AddUserOnAfterPersonalSource(user, ids, personal.Bindings); err != nil {
		return err
	}
	if syncer, ok := a.(userStateResyncer); ok && recover {
		return syncer.SyncUserState(user.UserID)
	}
	return nil
}

func setAdapterUserAccess(a core.CoreAdapter, user core.User, ids []string, recover bool) error {
	if strict, ok := a.(synchronousUserAdapter); ok {
		return strict.SetUserAccess(user, ids, recover)
	}
	scoped, isScoped := a.(core.ScopedUserAdder)
	var err error
	switch {
	case len(ids) == 0:
		err = a.RemoveUser(user.UserID)
	case isScoped:
		err = scoped.AddUserOn(user, ids)
	default:
		err = a.AddUser(user)
	}
	if syncer, ok := a.(userStateResyncer); ok && err == nil && recover {
		return syncer.SyncUserState(user.UserID)
	}
	return err
}

// A configured mtg secret keeps working independently of individual roster
// entries. Still deliver the change to every core; return an accounting-only receipt
// until the shared binding is removed or a different revision supersedes it.
func (s *Server) sharedSecretAccess() bool {
	for _, a := range s.cfg.Adapters {
		if a.Name() != "mtproto" || core.IsAbsent(a) {
			continue
		}
		if p, ok := a.(core.Provisionable); ok && p.Provisioned() {
			return true
		}
		for _, owner := range s.accepted {
			if owner == a {
				return true
			}
		}
	}
	return false
}

func grantHasCredentials(protocol string, u core.User) bool {
	switch protocol {
	case "hysteria":
		return u.HysteriaPassword != ""
	case "xray", "mieru", "shadowsocks":
		return u.XrayUUID != "" && u.Username != ""
	case "naive":
		return u.NaivePassword != "" && u.Username != ""
	case "tuic":
		return u.TuicUUID != "" && u.TuicPassword != ""
	case "anytls":
		return u.AnytlsPassword != ""
	case "shadowtls":
		return u.ShadowtlsPassword != ""
	case "amneziawg":
		return u.AmneziaWGPublicKey != "" && (u.AmneziaWGAllowedIP != "" || u.AmneziaWGAllowedIP3 != "")
	case "mtproto":
		return true // shared-secret protocol, membership is accounting only
	default:
		return false
	}
}
