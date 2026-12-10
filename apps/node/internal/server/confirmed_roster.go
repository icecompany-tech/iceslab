package server

import (
	"crypto/rand"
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
		selected := s.inboundsByAdapter(*u.InboundIDs)
		for _, a := range scope.adapters {
			ids := selected[a]
			var err error
			if len(ids) == 0 {
				err = a.RemoveUser(u.UserID)
			} else {
				err = a.(core.ScopedUserAdder).AddUserOn(asCoreUser(u), ids)
			}
			if err != nil {
				res.OK = false
				res.Error = "confirmed adapter refused roster update"
			}
		}
		results = append(results, res)
	}
	writeJSON(w, 200, dto.AddUsersResponse{Results: results})
}
