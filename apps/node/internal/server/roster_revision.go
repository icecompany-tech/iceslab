package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

var errMembershipRevisionRequired = errors.New("MEMBERSHIP_REVISION_REQUIRED")

// Called under pushMu. Serializing the lookup and write with reconcile closes
// the race with the first revision of a previously legacy subject.
func (s *Server) withRosterRevision(rawID string, apply func(string, userRevision) error) error {
	id, err := uuid.Parse(rawID)
	store := s.revisions
	if err != nil || store == nil || store.dir == "" {
		// Non-UUID legacy identities cannot acquire a revision. A node without
		// a state directory cannot accept revisioned requests either.
		return apply(rawID, userRevision{})
	}
	if err := store.prepare(); err != nil {
		return errRevisionStoreUnavailable
	}
	userID := id.String()
	unlock, err := store.lock(userID)
	if err != nil {
		return errRevisionStoreUnavailable
	}
	defer unlock()
	current, err := store.load(userID)
	if err != nil {
		return errRevisionStoreUnavailable
	}
	return apply(userID, current)
}

func (s *Server) applyRosterUser(u dto.AddUserRequest, restore bool) error {
	return s.withRosterRevision(u.UserID, func(id string, current userRevision) error {
		u.UserID = id
		if current.Revision != 0 {
			if !restore {
				return errMembershipRevisionRequired
			}
			return s.restoreRosterRevision(u, current)
		}
		if failed := s.addUser(u); len(failed) != 0 {
			return fmt.Errorf("active adapters failed: %s", strings.Join(failed, ", "))
		}
		return nil
	})
}

func (s *Server) restoreRosterRevision(u dto.AddUserRequest, current userRevision) error {
	// A full roster can repair a confirmed desired state. A changed or
	// pending state needs a new versioned delivery, even after a restart.
	var add *dto.AddUserRequest
	if u.InboundIDs == nil {
		return errMembershipRevisionRequired
	}
	if len(*u.InboundIDs) != 0 {
		if !normalizeRevisionGrant(&u, u.UserID) {
			return errMembershipRevisionRequired
		}
		add = &u
	}
	if current.AppliedBy == "" || current.AccountingOnly || !current.PersonalSource.permitsOrdinary(*u.InboundIDs, current.Revision) || current.Digest != revisionGrantDigest(add) ||
		s.sharedSecretAccess() || !s.canProveAWG(add) {
		return errMembershipRevisionRequired
	}
	access := s.revisionAccess(u.UserID, add)
	if !access.complete {
		return errMembershipRevisionRequired
	}
	if err := s.applyUserRevision(access, current, current.Revision, current.Digest, false); err != nil {
		return err
	}
	if !s.canProveAWG(add) {
		return errMembershipRevisionRequired
	}
	return nil
}

func replyRosterWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMembershipRevisionRequired):
		writeError(w, http.StatusConflict, errMembershipRevisionRequired.Error(), "use versioned membership reconciliation")
	case errors.Is(err, errRevisionStoreUnavailable):
		writeError(w, http.StatusServiceUnavailable, errRevisionStoreUnavailable.Error(), "cannot confirm node revision")
	default:
		writeError(w, http.StatusInternalServerError, "ADAPTER_FAILED", err.Error())
	}
}
