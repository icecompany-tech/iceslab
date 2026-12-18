package cascades

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// greHandover is persisted with the incumbent under the allocation lock.
type greHandover struct {
	PredecessorID       uuid.UUID
	PredecessorRevision int64
	PredecessorUntil    time.Time
	Candidate           greAttemptState
	ActivationSent      [2]bool
}

const (
	greHandoverLead         = 15 * time.Second
	greHandoverMinRemaining = 5 * time.Second
)

func greHandoverWindow(until, now time.Time) bool {
	return now.Add(greHandoverMinRemaining).Before(until) && !now.Add(greHandoverLead).Before(until)
}

func planGREHandover(a GREAllocation, current greAttemptState, observed GREGenerations, attemptID uuid.UUID, floor int64, now time.Time) (greHandover, error) {
	if now.IsZero() || attemptID == uuid.Nil || attemptID == current.ID || floor < a.Revision || floor >= math.MaxInt64-1 {
		return greHandover{}, ErrInvalidWrite
	}
	_, until, err := activeGREEndpoint(a, current, a.From, observed, now)
	if err != nil {
		return greHandover{}, err
	}
	if !greHandoverWindow(until, now) {
		return greHandover{}, ErrGREMaterialChanged
	}
	next := a
	next.Revision = floor + 1
	deadline := now.Add(wire.GREProofLifetime)
	return greHandover{
		PredecessorID: current.ID, PredecessorRevision: a.Revision, PredecessorUntil: until,
		Candidate: greAttemptState{ID: attemptID, Allocation: next, Revision: next.Revision, Generations: observed,
			Phase: wire.GREPrepare, Deadline: deadline, IntentUntil: deadline},
	}, nil
}

func (h *greHandover) matches(a GREAllocation, active greAttemptState, observed GREGenerations, now time.Time) bool {
	if a.Withdrawn || a.Revision != h.PredecessorRevision || active.ID != h.PredecessorID ||
		h.Candidate.Generations != observed || !now.Before(h.PredecessorUntil) || !h.Candidate.current(now) {
		return false
	}
	active.Handover = nil // check the incumbent lease, independent of publication
	_, until, err := activeGREEndpoint(a, active, a.From, observed, now)
	return err == nil && until.Equal(h.PredecessorUntil)
}

// markActivation records possible delivery before dispatching an Activate.
// A lost reply can therefore never look like an unmodified incumbent.
func (h *greHandover) markActivation(a GREAllocation, active greAttemptState, observed GREGenerations, node uuid.UUID, now time.Time) error {
	if !h.matches(a, active, observed, now) || h.Candidate.Phase != wire.GREActivate {
		return ErrGREMaterialChanged
	}
	switch node {
	case a.From:
		h.ActivationSent[0] = true
	case a.To:
		h.ActivationSent[1] = true
	default:
		return ErrInvalidWrite
	}
	return nil
}

func (h *greHandover) accept(authenticatedNode uuid.UUID, ack wire.GREACK, now time.Time) error {
	if authenticatedNode == uuid.Nil || authenticatedNode != ack.NodeID {
		return ErrInvalidWrite
	}
	if !now.Before(h.PredecessorUntil) || !h.Candidate.current(now) {
		return ErrGREMaterialChanged
	}
	if ack.Phase == wire.GREActivated {
		if ack.NodeID == h.Candidate.Allocation.From && !h.ActivationSent[0] ||
			ack.NodeID == h.Candidate.Allocation.To && !h.ActivationSent[1] {
			return ErrGREMaterialChanged
		}
	}
	return h.Candidate.accept(ack, now)
}

// promoted returns a lease only after both ends acknowledged the staged
// revision. The caller must update the durable selection and sync effects
// atomically. It never publishes a candidate while only one end switched.
func (h *greHandover) promoted(a GREAllocation, active greAttemptState, observed GREGenerations, now time.Time) (greAttemptState, error) {
	if !h.matches(a, active, observed, now) || h.ActivationSent != [2]bool{true, true} {
		return greAttemptState{}, ErrGREMaterialChanged
	}
	if _, _, err := activeGREEndpoint(h.Candidate.Allocation, h.Candidate, a.From, observed, now); err != nil {
		return greAttemptState{}, fmt.Errorf("promote GRE handover: %w", err)
	}
	return h.Candidate, nil
}

// failure requires pair removal once activation could have reached an agent.
// An uncommitted stage otherwise expires independently of the incumbent.
func (s *greAttemptState) invalidateHandover(now time.Time) {
	if s.Handover.ActivationSent != [2]bool{} {
		if s.IntentUntil.IsZero() {
			s.IntentUntil = s.Deadline
		}
		s.Deadline = now // make both endpoints enter the normal fenced removal path
		s.Restart = true
	}
	s.Handover = nil
}

func (h *greHandover) progress(now time.Time) (GREProgress, error) {
	p, err := h.Candidate.progress(now)
	if err != nil {
		return GREProgress{}, err
	}
	p.renewing, p.Ready = true, now.Before(h.PredecessorUntil) && h.ActivationSent == [2]bool{}
	for i := range p.Commands {
		d := &p.Commands[i]
		d.Intent.Predecessor = &wire.GREPredecessor{Revision: strconv.FormatInt(h.PredecessorRevision, 10), AttemptID: h.PredecessorID}
		if h.PredecessorUntil.Before(d.Deadline) {
			d.Deadline = h.PredecessorUntil
		}
	}
	return p, nil
}

// The cascade row is edited before the GRE allocation by topology writers.
// Read its committed version without taking a reverse lock order.
func greHandoverTopology(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation) (time.Time, error) {
	row, err := q.CascadeByID(ctx, a.CascadeID)
	if cascadeNoRows(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read GRE handover topology version: %w", err)
	}
	ok, err := stillDesiredGRE(ctx, tx, a)
	if err != nil || !ok {
		return time.Time{}, err
	}
	return row.UpdatedAt, nil
}

func (w *Writer) stageGREHandover(ctx context.Context, link uuid.UUID, observed GREGenerations, now time.Time) (GREProgress, error) {
	return w.editGREAttemptTx(ctx, link, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == uuid.Nil {
			return ErrNoRow
		}
		if err := s.observe(ctx, q, a, observed, now); err != nil {
			return err
		}
		if s.Phase != wire.GREActivated {
			return nil
		}
		version, err := greHandoverTopology(ctx, tx, q, a)
		if err != nil {
			return err
		}
		if version.IsZero() || !version.Equal(s.TopologyVersion) {
			if s.Handover != nil {
				s.invalidateHandover(now)
				return s.observe(ctx, q, a, observed, now)
			}
			return nil
		}
		if s.Handover != nil {
			return nil
		}
		_, until, err := activeGREEndpoint(a, *s, a.From, observed, now)
		if err != nil {
			return err
		}
		if !greHandoverWindow(until, now) {
			return nil // another sweep, or natural expiry if too late
		}
		h, err := planGREHandover(a, *s, observed, uuid.New(), max(a.Revision, s.RevisionFloor), now)
		if err != nil {
			return err
		}
		s.Handover, s.RevisionFloor = &h, h.Candidate.Revision
		return nil
	})
}

// Check the persisted identity before sending. An activation is conservatively
// marked as possibly delivered even if the worker stops before sending it.
func (w *Writer) authorizeGREHandoverDispatch(ctx context.Context, d GREDispatch, observed GREGenerations, now time.Time) (GREProgress, bool, error) {
	var send bool
	p, err := w.editGREAttemptTx(ctx, d.LinkID, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if err := s.observe(ctx, q, a, observed, now); err != nil {
			return err
		}
		h := s.Handover
		if h == nil || h.Candidate.ID != d.AttemptID || h.Candidate.Phase != d.Command {
			return nil
		}
		version, err := greHandoverTopology(ctx, tx, q, a)
		if err != nil {
			return err
		}
		if version.IsZero() || !version.Equal(s.TopologyVersion) {
			s.invalidateHandover(now)
			return s.observe(ctx, q, a, observed, now)
		}
		progress, err := h.progress(now)
		if err != nil {
			return err
		}
		for _, command := range progress.Commands {
			if command.GRECommand == d.GRECommand {
				send = true
				break
			}
		}
		if send && d.Command == wire.GREActivate {
			return h.markActivation(a, *s, observed, d.NodeID, now)
		}
		return nil
	})
	return p, send && err == nil, err
}

func (w *Writer) acceptGREHandoverACK(ctx context.Context, d GREDispatch, ack wire.GREACK, observed GREGenerations, now time.Time) (GREProgress, error) {
	if ack.GREIdentity != d.GREIdentity {
		return GREProgress{}, ErrGREMaterialChanged
	}
	return w.editGREAttemptTx(ctx, d.LinkID, now, func(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if err := s.observe(ctx, q, a, observed, now); err != nil {
			return err
		}
		h := s.Handover
		if h == nil || h.Candidate.ID != d.AttemptID || h.Candidate.Phase != d.Command {
			return nil // a concurrent worker already advanced or withdrew the stage
		}
		version, err := greHandoverTopology(ctx, tx, q, a)
		if err != nil {
			return err
		}
		if version.IsZero() || !version.Equal(s.TopologyVersion) {
			s.invalidateHandover(now)
			return s.observe(ctx, q, a, observed, now)
		}
		if err := h.accept(d.NodeID, ack, now); err != nil {
			return err
		}
		if h.Candidate.Phase != wire.GREActivated {
			return nil
		}
		next, err := h.promoted(a, *s, observed, now)
		if err != nil {
			return err
		}
		changed, err := q.PromoteGREHandover(ctx, sqlcgen.PromoteGREHandoverParams{LinkID: a.LinkID, ExpectedRevision: a.Revision, NextRevision: next.Revision})
		if err != nil {
			return fmt.Errorf("commit GRE handover revision: %w", err)
		}
		if changed != 1 {
			return ErrGREMaterialChanged
		}
		next.RevisionFloor = s.RevisionFloor
		next.TopologyVersion = s.TopologyVersion
		*s = next
		return w.enqueueGREActivationDrawings(ctx, tx, a)
	})
}

func (w *Writer) abortGREHandover(ctx context.Context, d GREDispatch, now time.Time) (GREProgress, error) {
	return w.editGREAttempt(ctx, d.LinkID, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.Handover != nil && s.Handover.Candidate.ID == d.AttemptID && s.Handover.ActivationSent != [2]bool{} {
			s.invalidateHandover(now)
		}
		return s.observe(ctx, q, a, s.Generations, now)
	})
}
