package cascades

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREGenerations is the last live generation of each end, in allocation order.
// Callers must obtain these over registered mTLS sessions.
type GREGenerations struct {
	From, To uuid.UUID
}

func (g GREGenerations) valid() bool {
	return g.From != uuid.Nil && g.To != uuid.Nil && g.From != g.To
}

// GREProgress is the durable phase barrier and the commands still owed by its
// peers. Ready is meaningful only at the observation time of the returned view.
type GREProgress struct {
	Phase    wire.GREPhase
	Ready    bool
	Commands []GREDispatch
	renewing bool
	protocol string
}

// GREDispatch separates the phase command from agent admission material.
type GREDispatch struct {
	wire.GRECommand
	Intent    wire.GREAdmittedIntent
	Deadline  time.Time
	PeerProof *wire.GREPeerProof
	Withdraws int64
}

type greAttemptState struct {
	ID              uuid.UUID
	Allocation      GREAllocation
	Revision        int64
	Generations     GREGenerations
	Phase           wire.GREPhase
	Deadline        time.Time
	IntentUntil     time.Time
	RemoveUntil     time.Time
	Acks            [2]*wire.GREACK
	Prepared        [2]*wire.GREACK
	Probed          [2]*wire.GREACK
	Restart         bool
	InitialRetry    *greInitialRetry `json:",omitempty"`
	Handover        *greHandover     `json:",omitempty"`
	RevisionFloor   int64            `json:",omitempty"`
	TopologyVersion time.Time        `json:",omitzero"`
	Protocol        string           `json:",omitempty"`
}

// Attempts written before multiprotocol admission could only carry SS2022.
func (s greAttemptState) linkProtocol() string {
	if s.Protocol == "" {
		return "shadowsocks"
	}
	return s.Protocol
}

func (s greAttemptState) intentDeadline() time.Time {
	if s.IntentUntil.IsZero() {
		return s.Deadline
	}
	return s.IntentUntil
}

func (s greAttemptState) current(now time.Time) bool {
	if !now.Before(s.Deadline) {
		return false
	}
	for _, ack := range s.Acks {
		if ack != nil && (ack.ExpiresAt == nil || !now.Before(*ack.ExpiresAt)) {
			return false
		}
	}
	return true
}

func (s greAttemptState) identity(side int) wire.GREIdentity {
	a := s.Allocation
	id := wire.GREIdentity{
		LinkID: a.LinkID, Revision: strconv.FormatInt(s.Revision, 10), AttemptID: s.ID,
		NodeID: a.From, PeerNodeID: a.To, Generation: s.Generations.From, PeerGeneration: s.Generations.To,
	}
	if side == 1 {
		id.NodeID, id.PeerNodeID = id.PeerNodeID, id.NodeID
		id.Generation, id.PeerGeneration = id.PeerGeneration, id.Generation
	}
	return id
}

func (s *greAttemptState) progress(now time.Time) (GREProgress, error) {
	if s.Handover != nil {
		return s.Handover.progress(now)
	}
	out := GREProgress{Phase: s.Phase, Ready: s.Phase == wire.GREActivated && s.current(now), protocol: s.linkProtocol()}
	if s.Phase == wire.GREActivated || s.Phase == wire.GRERemoved {
		return out, nil
	}
	for i, ack := range s.Acks {
		if ack != nil {
			continue
		}
		identity := s.identity(i)
		local, err := s.Allocation.GREMaterials(identity.NodeID)
		if err != nil {
			return GREProgress{}, fmt.Errorf("render GRE phase material: %w", err)
		}
		local.Revision = identity.Revision
		deadline, intentUntil := s.Deadline, s.intentDeadline()
		removeOnly := s.Phase == wire.GRERemove
		if removeOnly {
			// Keep retries identical while the cleanup admission is current.
			// A renewed window on the withdrawal revision only permits remove.
			if !now.Before(s.RemoveUntil) {
				s.RemoveUntil = now.UTC().Add(wire.GREProofLifetime)
			}
			deadline, intentUntil = s.RemoveUntil, s.RemoveUntil
		}
		proof, err := s.peerProof(i, now)
		if err != nil {
			return GREProgress{}, err
		}
		dispatch := GREDispatch{
			GRECommand: wire.GRECommand{GREIdentity: identity, Command: s.Phase},
			Intent: wire.GREAdmittedIntent{GREIdentity: identity, Material: local,
				ValidUntil: intentUntil, RemoveOnly: removeOnly},
			Deadline: deadline, PeerProof: proof,
		}
		if removeOnly {
			dispatch.Withdraws = max(s.Allocation.Revision, s.RevisionFloor)
		}
		out.Commands = append(out.Commands, dispatch)
	}
	return out, nil
}

// StartGREAttempt pins an active allocation revision and two live generations.
// The caller generates one attempt ID and reuses it after a lost response.
// Product wiring intentionally remains disabled.
func (w *Writer) StartGREAttempt(ctx context.Context, link, attempt uuid.UUID, revision int64, generations GREGenerations, now time.Time) (GREProgress, error) {
	if attempt == uuid.Nil || revision <= 0 || !generations.valid() {
		return GREProgress{}, ErrInvalidWrite
	}
	return w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == attempt {
			if s.Allocation.Revision != revision {
				return ErrGREMaterialChanged
			}
			return s.observe(ctx, q, a, generations, now)
		}
		return s.start(a, attempt, revision, generations, now)
	})
}

func (s *greAttemptState) start(a GREAllocation, attempt uuid.UUID, revision int64, generations GREGenerations, now time.Time) error {
	if a.Withdrawn || revision != a.Revision || (s.ID != uuid.Nil && (s.Phase != wire.GRERemoved || revision <= s.Revision)) {
		return ErrGREMaterialChanged
	}
	*s = greAttemptState{
		ID: attempt, Allocation: a, Revision: a.Revision, Generations: generations, Phase: wire.GREPrepare,
		Deadline: now.Add(wire.GREProofLifetime), IntentUntil: now.Add(wire.GREProofLifetime),
	}
	return nil
}

// ResumeGREAttempt rebuilds unacknowledged work after a panel restart and
// turns an expired or invalid pair into two durable removal commands.
func (w *Writer) ResumeGREAttempt(ctx context.Context, link uuid.UUID, generations GREGenerations, now time.Time) (GREProgress, error) {
	if !generations.valid() {
		return GREProgress{}, ErrInvalidWrite
	}
	return w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == uuid.Nil {
			return ErrNoRow
		}
		return s.observe(ctx, q, a, generations, now)
	})
}

// AbortGREAttempt immediately schedules withdrawal on both ends after an
// explicit apply or transport failure. An older worker cannot abort a newer
// attempt. Lost delivery is still bounded by the agent's original lease.
func (w *Writer) AbortGREAttempt(ctx context.Context, link, attempt uuid.UUID, generations GREGenerations, now time.Time) (GREProgress, error) {
	if attempt == uuid.Nil || !generations.valid() {
		return GREProgress{}, ErrInvalidWrite
	}
	return w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID != attempt {
			return ErrGREMaterialChanged
		}
		if s.Phase != wire.GRERemove && s.Phase != wire.GRERemoved {
			if s.IntentUntil.IsZero() {
				s.IntentUntil = s.Deadline
			}
			s.Deadline = now
		}
		return s.observe(ctx, q, a, generations, now)
	})
}

// AcceptGREACK uses the identity of the mTLS request that produced the ACK.
// If the attempt expired meanwhile, it persists cleanup and ignores the late ACK.
func (w *Writer) AcceptGREACK(ctx context.Context, authenticatedNode uuid.UUID, ack wire.GREACK, now time.Time) (GREProgress, error) {
	if authenticatedNode == uuid.Nil || authenticatedNode != ack.NodeID {
		return GREProgress{}, ErrInvalidWrite
	}
	return w.editGREAttemptTx(ctx, ack.LinkID, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == uuid.Nil {
			return ErrNoRow
		}
		before, revision := s.Phase, s.Revision
		if err := s.observe(ctx, q, a, s.Generations, now); err != nil {
			return err
		}
		if s.Phase == wire.GRERemove && (before != s.Phase || revision != s.Revision) {
			return nil
		}
		if err := s.accept(ack, now); err != nil {
			return err
		}
		if before != s.Phase && s.Phase == wire.GREActivated {
			if GREProductionAdmitted {
				version, err := greHandoverTopology(ctx, tx, q, a)
				if err != nil {
					return err
				}
				if version.IsZero() || !version.Equal(s.TopologyVersion) {
					return ErrInvalidWrite
				}
			}
			return w.enqueueGREActivationDrawings(ctx, tx, a)
		}
		retry := s.InitialRetry != nil && s.InitialRetry.Revision == 0
		if before != s.Phase && s.Phase == wire.GRERemoved && (s.Restart || retry) && a.Withdrawn && a.Revision == s.Revision {
			// A replacement can start only after both agents have fenced
			// the old material. Recheck the latest topology before rearming.
			retry = retry && !s.Restart
			var eligible bool
			var err error
			if retry {
				eligible, err = checkGREInitialRetryPlan(ctx, tx, q, a, *s)
			} else {
				eligible, err = stillDesiredGRE(ctx, tx, a)
			}
			if err != nil {
				return err
			}
			s.Restart = false
			if !eligible {
				if retry {
					s.InitialRetry = nil
				}
				return nil
			}
			row, err := q.ReviseGREPair(ctx, sqlcgen.ReviseGREPairParams{
				LinkID: a.LinkID, ExpectedRevision: a.Revision, FromOuter: a.FromOuter, ToOuter: a.ToOuter, Mtu: a.MTU,
			})
			if cascadeNoRows(err) {
				return ErrGREMaterialChanged
			}
			if err != nil {
				return fmt.Errorf("reserve GRE renewal revision: %w", err)
			}
			if retry {
				s.InitialRetry.Revision = row.Revision
			}
		}
		return nil
	})
}

func (w *Writer) enqueueGREActivationDrawings(ctx context.Context, tx cascadeTx, a GREAllocation) error {
	if w.deps.Effects == nil {
		return nil
	}
	for _, node := range []uuid.UUID{a.From, a.To} {
		if err := w.deps.Effects.EnqueueInboundSync(ctx, tx, node); err != nil {
			return fmt.Errorf("enqueue GRE drawing after both activation receipts: %w", err)
		}
	}
	return nil
}

func (s *greAttemptState) observe(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, observed GREGenerations, now time.Time) error {
	if s.Phase == wire.GRERemoved {
		return nil
	}
	refreshRemoval := s.Phase == wire.GRERemove
	if s.InitialRetry != nil && s.InitialRetry.Revision == 0 &&
		(s.Generations != observed || !a.Withdrawn && a.Revision > s.Revision) {
		s.InitialRetry = nil
	}
	if s.Handover != nil && !s.Handover.matches(a, *s, observed, now) {
		s.invalidateHandover(now)
	}
	if refreshRemoval {
		if s.Generations == observed && a.Withdrawn {
			return nil
		}
		// Even the unchanged agent sees a new peer generation. Both ends
		// must admit it on a higher revision and acknowledge that revision.
		if a.Revision < s.Revision {
			return ErrGREMaterialChanged
		}
	} else if !a.Withdrawn && a.Revision == s.Revision && s.Generations == observed && s.current(now) && s.hasPreviousGREProofs(now) {
		return nil
	}
	if !a.Withdrawn && a.Revision > s.Revision {
		// The row stores the replacement's material, while this attempt
		// still describes the previous material that must be removed.
		s.Restart = true
	} else if !refreshRemoval {
		s.Restart = s.Restart || GREProductionAdmitted && s.Phase == wire.GREActivated && !a.Withdrawn &&
			a.Revision == s.Revision && s.Generations == observed && !s.current(now)
	}
	// Stop exposing the path before sending either Remove. In-flight old
	// commands remain bounded by their original deadline at the agents.
	revision := a.Revision
	if refreshRemoval || !a.Withdrawn || revision <= s.RevisionFloor {
		next, err := q.AdvanceGREWithdrawal(ctx, sqlcgen.AdvanceGREWithdrawalParams{
			LinkID: a.LinkID, ExpectedRevision: a.Revision, RevisionFloor: s.RevisionFloor,
		})
		if cascadeNoRows(err) {
			return ErrGREMaterialChanged
		}
		if err != nil {
			return fmt.Errorf("fence GRE attempt: %w", err)
		}
		revision = next
	}
	if revision <= s.Revision {
		return ErrGREMaterialChanged
	}
	if s.IntentUntil.IsZero() {
		s.IntentUntil = s.Deadline
	}
	s.Revision, s.Phase, s.Generations = revision, wire.GRERemove, observed
	s.Acks = [2]*wire.GREACK{}
	s.Prepared, s.Probed = [2]*wire.GREACK{}, [2]*wire.GREACK{}
	s.RemoveUntil = time.Time{}
	return nil
}

func (s *greAttemptState) accept(ack wire.GREACK, now time.Time) error {
	if s.Phase == wire.GRERemove && !now.Before(s.RemoveUntil) {
		return ErrGREMaterialChanged
	}
	side := 0
	if ack.NodeID == s.Allocation.To {
		side = 1
	}
	if ack.GREIdentity != s.identity(side) {
		return ErrGREMaterialChanged
	}
	switch s.Phase {
	case wire.GREPrepare:
		return s.advance(side, ack, wire.GREPrepared, wire.GREProbe, now)
	case wire.GREProbe:
		return s.advance(side, ack, wire.GREProbed, wire.GREActivate, now)
	case wire.GREActivate:
		return s.advance(side, ack, wire.GREActivated, wire.GREActivated, now)
	case wire.GRERemove:
		return s.advance(side, ack, wire.GRERemoved, wire.GRERemoved, now)
	case wire.GREActivated, wire.GRERemoved:
		if s.Acks[side] != nil && sameGREACK(*s.Acks[side], ack) {
			return nil
		}
	case wire.GREPrepared, wire.GREProbed:
		return ErrGREMaterialChanged
	}
	return ErrGREMaterialChanged
}

func sameGREACK(a, b wire.GREACK) bool {
	if a.Phase != b.Phase || a.GREIdentity != b.GREIdentity {
		return false
	}
	if a.ExpiresAt == nil || b.ExpiresAt == nil {
		return a.ExpiresAt == nil && b.ExpiresAt == nil
	}
	return a.ExpiresAt.Equal(*b.ExpiresAt)
}

func (s *greAttemptState) advance(side int, ack wire.GREACK, match, next wire.GREPhase, now time.Time) error {
	if ack.Phase != match {
		return ErrGREMaterialChanged
	}
	if old := s.Acks[side]; old != nil {
		if sameGREACK(*old, ack) {
			return nil
		}
		return ErrGREMaterialChanged
	}
	if match == wire.GRERemoved {
		if ack.ExpiresAt != nil {
			return ErrInvalidWrite
		}
	} else if ack.ExpiresAt == nil || !now.Before(*ack.ExpiresAt) || ack.ExpiresAt.After(s.Deadline) {
		return ErrInvalidWrite
	}
	s.Acks[side] = &ack
	if s.Acks[1-side] != nil {
		s.Phase = next
		if next == wire.GREActivated {
			s.Prepared, s.Probed = [2]*wire.GREACK{}, [2]*wire.GREACK{}
		}
		if next != match {
			switch match {
			case wire.GREPrepared:
				s.Prepared = s.Acks
			case wire.GREProbed:
				s.Probed = s.Acks
			case wire.GREPrepare, wire.GREProbe, wire.GREActivate, wire.GRERemove, wire.GREActivated, wire.GRERemoved:
				return ErrGREMaterialChanged
			}
			// Each successive phase must fit within both existing proofs.
			for _, proof := range s.Acks {
				if proof.ExpiresAt != nil && proof.ExpiresAt.Before(s.Deadline) {
					s.Deadline = *proof.ExpiresAt
				}
			}
			s.Acks = [2]*wire.GREACK{}
		}
	}
	return nil
}

func (w *Writer) editGREAttempt(ctx context.Context, link uuid.UUID, now time.Time, edit func(context.Context, *sqlcgen.Queries, GREAllocation, *greAttemptState) error) (GREProgress, error) {
	return w.editGREAttemptTx(ctx, link, now, func(ctx context.Context, _ cascadeTx, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		return edit(ctx, q, a, s)
	})
}

func (w *Writer) editGREAttemptTx(ctx context.Context, link uuid.UUID, now time.Time, edit func(context.Context, cascadeTx, *sqlcgen.Queries, GREAllocation, *greAttemptState) error) (GREProgress, error) {
	if w == nil || w.db == nil || link == uuid.Nil || now.IsZero() {
		return GREProgress{}, ErrInvalidWrite
	}
	var out GREProgress
	err := beginCascadeTx(ctx, w.db, func(tx cascadeTx) error {
		q := sqlcgen.New(tx)
		// Topology writers lock the cascade before its allocation. A final
		// Remove ACK can rearm the link, so take the same order before
		// testing the current topology. Deleted cascades retain tombstones.
		allocation, err := q.FindGREAllocation(ctx, link)
		if cascadeNoRows(err) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("read GRE allocation owner: %w", err)
		}
		if _, err := q.LockCascade(ctx, allocation.CascadeID); err != nil && !cascadeNoRows(err) {
			return fmt.Errorf("lock GRE cascade: %w", err)
		}
		row, err := q.LockGREAllocation(ctx, link)
		if cascadeNoRows(err) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("lock GRE allocation: %w", err)
		}
		data, err := q.ReadGREAttempt(ctx, link)
		var s greAttemptState
		switch {
		case err == nil:
			if err := json.Unmarshal(data, &s); err != nil {
				return fmt.Errorf("decode GRE attempt: %w", err)
			}
			if s.ID == uuid.Nil || s.Allocation.LinkID != link {
				return errors.New("invalid persisted GRE attempt")
			}
		case !cascadeNoRows(err):
			return fmt.Errorf("read GRE attempt: %w", err)
		}
		if err := edit(ctx, tx, q, greAllocation(row), &s); err != nil {
			return err
		}
		out, err = s.progress(now)
		if err != nil {
			return err
		}
		data, err = json.Marshal(s)
		if err != nil {
			return fmt.Errorf("encode GRE attempt: %w", err)
		}
		if err := q.SaveGREAttempt(ctx, sqlcgen.SaveGREAttemptParams{LinkID: link, State: data}); err != nil {
			return fmt.Errorf("persist GRE attempt: %w", err)
		}
		return nil
	})
	if err != nil {
		return GREProgress{}, fmt.Errorf("update GRE attempt: %w", err)
	}
	return out, nil
}

// Abort only the matching attempt and revision. A late response from an old
// activation must never fence a later attempt for the same allocation.
func (w *Writer) abortDispatchedGRE(ctx context.Context, dispatch GREDispatch, now time.Time) (GREProgress, error) {
	return w.editGREAttempt(ctx, dispatch.LinkID, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if !s.matchesGREDispatch(dispatch) {
			return ErrGREMaterialChanged
		}
		if s.IntentUntil.IsZero() {
			s.IntentUntil = s.Deadline
		}
		s.Deadline = now
		return s.observe(ctx, q, a, s.Generations, now)
	})
}

func (s greAttemptState) matchesGREDispatch(dispatch GREDispatch) bool {
	side := 0
	if dispatch.NodeID == s.Allocation.To {
		side = 1
	}
	return s.identity(side) == dispatch.GREIdentity
}
