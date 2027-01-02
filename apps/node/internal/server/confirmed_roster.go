package server

import (
	"crypto/rand"
	"errors"
	"net/http"
	"slices"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// A receipt describes only this process's most recent push. Another push or
// membership change invalidates it before updating any listener or user.
type confirmedRoster struct {
	token    string
	ids      []string
	adapters []core.CoreAdapter
}

type retirementReply struct {
	dto.ErrorResponse
	ConfirmedInboundIDs []string `json:"confirmedInboundIds,omitempty"`
	RosterReceipt       string   `json:"rosterReceipt,omitempty"`
}

func (s *Server) replyAWGRetirement(w http.ResponseWriter, req dto.ApplyInboundsRequest, eligible bool) {
	reply := retirementReply{ErrorResponse: dto.ErrorResponse{Error: "AWG_RETIREMENT_PENDING", Message: "WireGuard interface retirement is not confirmed"}}
	if eligible {
		scope := s.eligibleRoster(req.Inbounds)
		if len(scope.ids) > 0 {
			scope.token = rand.Text()
			s.confirmed.Store(scope)
			reply.ConfirmedInboundIDs, reply.RosterReceipt = scope.ids, scope.token
		}
	}
	writeJSON(w, http.StatusServiceUnavailable, reply)
}

// Replacing a user's bindings is safe only if the adapter accepted its entire
// set. An empty set for the user then removes access on just that adapter.
func (s *Server) eligibleRoster(inbounds []dto.InboundDto) *confirmedRoster {
	out := &confirmedRoster{}
	byAdapter := make(map[core.CoreAdapter][]string)
	refused := make(map[core.CoreAdapter]bool)
	seen := make(map[string]bool, len(inbounds))
	for _, ib := range inbounds {
		if ib.ID == "" || seen[ib.ID] {
			return out
		}
		seen[ib.ID] = true
		a := s.owners[ib.ID]
		if a == nil || core.IsAbsent(a) || a.Name() == "amneziawg" {
			continue
		}
		if s.accepted[ib.ID] != a {
			refused[a] = true
		}
		byAdapter[a] = append(byAdapter[a], ib.ID)
	}
	for _, a := range s.cfg.Adapters {
		if len(byAdapter[a]) == 0 || refused[a] {
			continue
		}
		if _, ok := a.(core.ScopedUserAdder); !ok {
			continue
		}
		if _, ok := a.(core.InboundReconciler); !ok {
			continue
		}
		out.adapters = append(out.adapters, a)
		out.ids = append(out.ids, byAdapter[a]...)
	}
	slices.Sort(out.ids)
	return out
}

func (s *Server) handleConfirmedUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, 405, "METHOD_NOT_ALLOWED", "POST only")
		return
	}
	var req struct {
		dto.AddUsersRequest
		OnlyInboundIDs []string `json:"onlyInboundIds"`
		RosterReceipt  string   `json:"rosterReceipt"`
	}
	if decodeJSONBody(w, r, &req) != nil {
		return
	}
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	scope := s.confirmed.Load()
	slices.Sort(req.OnlyInboundIDs)
	if scope == nil || scope.token != req.RosterReceipt || !slices.Equal(scope.ids, req.OnlyInboundIDs) {
		writeError(w, 409, "STALE_ROSTER_RECEIPT", "full push must be retried")
		return
	}
	for _, u := range req.Users {
		if u.UserID == "" || u.InboundIDs == nil {
			writeError(w, 400, "INVALID_ROSTER_SCOPE", "explicit user and bindings required")
			return
		}
		for _, id := range *u.InboundIDs {
			if _, ok := slices.BinarySearch(scope.ids, id); !ok {
				writeError(w, 400, "INVALID_ROSTER_SCOPE", "binding outside confirmed scope")
				return
			}
		}
	}
	results := make([]dto.AddUsersResult, 0, len(req.Users))
	for _, u := range req.Users {
		res := dto.AddUsersResult{UserID: u.UserID, OK: true}
		err := s.withRosterRevision(u.UserID, func(id string, current userRevision) error {
			u.UserID = id
			if current.Revision != 0 {
				return s.restoreConfirmedRosterRevision(scope, u, current)
			}
			selected := s.inboundsByAdapter(*u.InboundIDs)
			var failed bool
			for _, a := range scope.adapters {
				ids := selected[a]
				var err error
				if len(ids) == 0 {
					err = a.RemoveUser(id)
				} else {
					err = a.(core.ScopedUserAdder).AddUserOn(asCoreUser(u), ids)
				}
				failed = failed || err != nil
			}
			if failed {
				return errors.New("confirmed adapter refused roster update")
			}
			return nil
		})
		if err != nil {
			res.OK = false
			res.Error = err.Error()
		}
		results = append(results, res)
	}
	writeJSON(w, 200, dto.AddUsersResponse{Results: results})
}

// The push and revision locks are held. A bounded receipt can restore an
// existing grant only when it contains that grant in full.
func (s *Server) restoreConfirmedRosterRevision(scope *confirmedRoster, u dto.AddUserRequest, current userRevision) error {
	if current.AppliedBy == "" || current.AccountingOnly || u.InboundIDs == nil ||
		u.Credentials.AmneziaWGAllowedIP != "" || u.Credentials.AmneziaWGAllowedIP3 != "" {
		return errMembershipRevisionRequired
	}
	count := len(*u.InboundIDs)
	if !normalizeRevisionGrant(&u, u.UserID) || len(*u.InboundIDs) != count ||
		!current.PersonalSource.permitsOrdinary(*u.InboundIDs, current.Revision) || current.Digest != revisionGrantDigest(&u) {
		return errMembershipRevisionRequired
	}
	for _, id := range *u.InboundIDs {
		a := s.accepted[id]
		if a == nil || s.owners[id] != a || !slices.Contains(scope.ids, id) || !slices.Contains(scope.adapters, a) {
			return errMembershipRevisionRequired
		}
	}
	access := s.revisionAccess(u.UserID, &u)
	if !access.ready() {
		return errMembershipRevisionRequired
	}
	// An adapter may update its cache before reporting a failed live write.
	// Persist pending first so another partial receipt cannot ACK that cache.
	// A successful bounded repair preserves the original full receipt's epoch.
	pending := current
	pending.AppliedBy = ""
	if err := s.revisions.save(u.UserID, pending); err != nil {
		return errRevisionStoreUnavailable
	}
	for _, a := range scope.adapters {
		ids := access.grants[a]
		if len(ids) == 0 {
			continue
		}
		if err := setReleasedUserAccess(a, access.user, ids, false, current.PersonalSource); err != nil {
			return errors.New("confirmed adapter refused roster update")
		}
		if verifier, ok := a.(userAccessVerifier); ok && !verifier.UserAccessMatches(access.user, ids) {
			return errors.New("confirmed adapter did not verify roster update")
		}
	}
	if err := s.revisions.save(u.UserID, current); err != nil {
		return errRevisionStoreUnavailable
	}
	return nil
}
