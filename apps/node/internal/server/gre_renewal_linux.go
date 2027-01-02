package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func decodeGREPredecessor(raw []byte) (wire.GREPredecessor, error) {
	var predecessor wire.GREPredecessor
	fields, err := readGREObject(bytes.NewReader(raw), "revision", "attemptId")
	if err != nil || json.Unmarshal(fields["revision"], &predecessor.Revision) != nil || greRevision(predecessor.Revision) == 0 {
		return predecessor, chain.ErrGREInvalid
	}
	var id string
	if json.Unmarshal(fields["attemptId"], &id) != nil {
		return predecessor, chain.ErrGREInvalid
	}
	predecessor.AttemptID, err = uuid.Parse(id)
	if err != nil || predecessor.AttemptID == uuid.Nil || predecessor.AttemptID.String() != id {
		return predecessor, chain.ErrGREInvalid
	}
	return predecessor, nil
}

func sameGREIntent(a, b wire.GREAdmittedIntent) bool {
	ap, bp := a.Predecessor, b.Predecessor
	a.Predecessor, b.Predecessor = nil, nil
	return a == b && (ap == nil && bp == nil || ap != nil && bp != nil && *ap == *bp)
}

func matchesGREPredecessor(next, old wire.GREAdmittedIntent, now time.Time) bool {
	prior := next.Predecessor
	if prior == nil || next.RemoveOnly || old.RemoveOnly || old.AttemptID == uuid.Nil || prior.AttemptID != old.AttemptID ||
		prior.Revision != old.Revision || next.AttemptID == old.AttemptID || greRevision(next.Revision) <= greRevision(old.Revision) ||
		!now.Before(old.ValidUntil) {
		return false
	}
	id, material := next.GREIdentity, next.Material
	id.AttemptID, id.Revision, material.Revision = old.AttemptID, old.Revision, old.Material.Revision
	return id == old.GREIdentity && material == old.Material
}

func intentForGREIdentity(active, staged map[uuid.UUID]wire.GREIntentProof, id wire.GREIdentity) wire.GREAdmittedIntent {
	if candidate := staged[id.LinkID].Intent; candidate.GREIdentity == id {
		return candidate
	}
	return active[id.LinkID].Intent
}

func deleteGREPeerProofs(proofs map[greProofKey]wire.GREPeerProof, target wire.GREIdentity) {
	delete(proofs, greProofKey{target, wire.GREPrepared})
	delete(proofs, greProofKey{target, wire.GREProbed})
}

func (a *greProofAuthority) promoteRenewal(intent wire.GREAdmittedIntent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	old, next := a.intents[intent.LinkID], a.staged[intent.LinkID]
	if !matchesGREPredecessor(intent, old.Intent, a.clock()) || !sameGREIntent(intent, next.Intent) {
		return chain.ErrGREStale
	}
	a.intents[intent.LinkID] = next
	delete(a.staged, intent.LinkID)
	deleteGREPeerProofs(a.peers, old.Intent.GREIdentity)
	return nil
}

// Serialize intent and phase changes around the in-memory slot promotion.
// Proof receipt can still proceed independently of local control execution.
func (s *greIntentService) serialize(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.commands.Lock()
		defer s.commands.Unlock()
		handler.ServeHTTP(w, r)
	})
}

func (s *greIntentService) registerRenewal(ctx context.Context, intent wire.GREAdmittedIntent, attempt chain.GREAttempt, slot int) error {
	if s.runtime == nil || s.authority == nil {
		return chain.ErrGREUnsupported
	}
	s.mu.Lock()
	active, existing := s.byLink[intent.LinkID], s.staged[intent.LinkID]
	s.mu.Unlock()
	if sameGREIntent(active.wire, intent) || sameGREIntent(existing.wire, intent) {
		_, err := s.authority.Admit(ctx, intent)
		return err
	}
	coordinator, ok := active.link.coordinator.(*chain.GRECoordinator)
	if !ok || slot != active.slot || !matchesGREPredecessor(intent, active.wire, s.clock()) ||
		existing.wire.Predecessor != nil && (s.clock().Before(existing.wire.ValidUntil) || attempt.Revision <= existing.link.intent.Revision) {
		return chain.ErrGREStale
	}
	if _, err := s.authority.Admit(ctx, intent); err != nil {
		return err
	}
	block := s.runtime.Accepted()
	fingerprint, err := chain.GREDrawingFingerprint(block)
	if err != nil || wire.ChainGRETunnel(block.GRETunnels[0]) != active.wire.Material {
		return chain.ErrGREUnverified
	}
	grant := registeredGREIntent{wire: intent, slot: slot, drawing: fingerprint, link: greControlLink{
		coordinator: coordinator, intent: attempt, confirm: grePeerConfirmer(s.authority, intent.GREIdentity),
	}}
	if _, err := coordinator.StageRenewal(ctx, grant.renewal()); err != nil {
		return err
	}
	s.mu.Lock()
	s.staged[intent.LinkID] = grant
	s.mu.Unlock()
	return nil
}

func (r registeredGREIntent) renewal() chain.GRERenewal {
	return chain.GRERenewal{Attempt: r.link.intent, PredecessorID: r.wire.Predecessor.AttemptID, PredecessorRevision: greRevision(r.wire.Predecessor.Revision)}
}

func (s *greIntentService) applyRenewal(ctx context.Context, candidate registeredGREIntent, cmd greControlCommand) (chain.GREProof, error) {
	c, ok := candidate.link.coordinator.(*chain.GRECoordinator)
	if !ok {
		return chain.GREProof{}, chain.ErrGREUnsupported
	}
	renewal := candidate.renewal()
	switch cmd.Command {
	case wire.GREPrepare:
		return c.StageRenewal(ctx, renewal)
	case wire.GREProbe:
		return c.ProbeRenewal(ctx, renewal, candidate.link.confirm)
	case wire.GREActivate:
		s.mu.Lock()
		committed := s.byLink[cmd.LinkID].wire.GREIdentity == candidate.wire.GREIdentity
		s.mu.Unlock()
		if committed {
			return c.ActivateRenewal(ctx, renewal, nil)
		}
		var ack chain.GREProof
		err := s.runtime.RenewGREProcess(ctx, cmd.LinkID.String(), candidate.wire.Predecessor.Revision, cmd.Revision, candidate.drawing,
			func(ctx context.Context) (time.Time, error) {
				var err error
				ack, err = c.ActivateRenewal(ctx, renewal, candidate.link.confirm)
				if err != nil {
					return time.Time{}, err
				}
				return ack.ExpiresAt, s.authority.promoteRenewal(candidate.wire)
			})
		if err != nil {
			if ack.Phase == chain.GREActivated {
				err = errors.Join(err, c.Suspend(ctx, cmd.AttemptID, cmd.revision))
			}
			return chain.GREProof{}, err
		}
		s.mu.Lock()
		s.byLink[cmd.LinkID] = candidate
		delete(s.staged, cmd.LinkID)
		s.mu.Unlock()
		return ack, nil
	default:
		return chain.GREProof{}, chain.ErrGREStale
	}
}
