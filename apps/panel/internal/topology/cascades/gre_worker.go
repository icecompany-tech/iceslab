package cascades

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREControlPlane uses authenticated, per-node GRE control connections.
type GREControlPlane interface {
	GREAgentTransport
	ReadGREGeneration(context.Context, uuid.UUID) (wire.GREGeneration, error)
	AdmitGREIntent(context.Context, uuid.UUID, wire.GREAdmittedIntent, time.Time) error
}

// PendingGRELinks returns durable attempts that may need another worker turn.
func (w *Writer) PendingGRELinks(ctx context.Context) ([]uuid.UUID, error) {
	ids, err := sqlcgen.New(w.db).PendingGREAttempts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pending GRE attempts: %w", err)
	}
	return ids, nil
}

// RunGRELink handles one durable attempt. Run on a single worker queue;
// concurrent deliveries of the same phase remain fenced by identity and lease.
func (w *Writer) RunGRELink(ctx context.Context, transport GREControlPlane, link uuid.UUID) (GREProgress, error) {
	return w.runGRELink(ctx, transport, link, false, func() time.Time { return time.Now().UTC() })
}

func (w *Writer) runGRELink(ctx context.Context, transport GREControlPlane, link uuid.UUID, renew bool, now func() time.Time) (GREProgress, error) {
	if w == nil || w.db == nil || transport == nil || link == uuid.Nil {
		return GREProgress{}, ErrInvalidWrite
	}
	row, err := sqlcgen.New(w.db).FindGREAllocation(ctx, link)
	if cascadeNoRows(err) {
		return GREProgress{}, ErrNoRow
	}
	if err != nil {
		return GREProgress{}, fmt.Errorf("find GRE worker allocation: %w", err)
	}
	return w.runGREPair(ctx, transport, greAllocation(row), renew, now)
}

func (w *Writer) runGREPair(ctx context.Context, transport GREControlPlane, allocation GREAllocation, renew bool, now func() time.Time) (GREProgress, error) {
	link, from, to := allocation.LinkID, allocation.From, allocation.To
	// Expire locally before contacting either node. In particular, a failed
	// generation lookup cannot keep an expired attempt ready in storage.
	progress, err := w.resumeGREWithoutObservation(ctx, link, now())
	if err != nil || progress.Phase == wire.GRERemoved {
		return progress, err
	}
	for step := range 5 { // prepare, probe, activate, optional remove, and terminal view
		generations, observed, err := observeGREPair(ctx, transport, from, to)
		if err != nil {
			if progress.Phase == wire.GRERemove {
				return w.removeReachableGRE(ctx, transport, link, generations, observed, err)
			}
			// A lookup failure after either end might have activated must
			// clear readiness and queue cleanup independently of the lookup.
			if progress.renewing || progress.Phase == wire.GREActivate || progress.Phase == wire.GREActivated {
				return w.fenceGREWithoutObservation(ctx, link, now(), err)
			}
			return progress, err
		}
		progress, err = w.ResumeGREAttempt(ctx, link, generations, now())
		if err == nil && renew && (step == 0 || progress.protocol != "shadowsocks") && !progress.renewing && (progress.Phase == wire.GREPrepare || progress.Phase == wire.GREProbe || progress.Phase == wire.GREActivate) {
			if proof, ok := transport.(GREProofPlane); !ok {
				return w.fenceGREWithoutObservation(ctx, link, now(), ErrGREMaterialChanged)
			} else if err := greRenewalCapabilities(ctx, proof, from, to, progress.protocol); err != nil {
				if initialGREPhase(progress.Phase) && retryableGREInterruption(err) && len(progress.Commands) != 0 {
					return w.failInitialGRE(ctx, progress.Commands[0], now(), progress, err)
				}
				return w.fenceGREWithoutObservation(ctx, link, now(), err)
			}
		}
		if err == nil && (progress.renewing || renew && progress.Phase == wire.GREActivated) {
			proof, ok := transport.(GREProofPlane)
			if !ok || !renew {
				return w.fenceGREWithoutObservation(ctx, link, now(), ErrGREMaterialChanged)
			}
			if err := greRenewalCapabilities(ctx, proof, from, to, progress.protocol); err != nil {
				return w.fenceGREWithoutObservation(ctx, link, now(), err)
			}
			progress, err = w.stageGREHandover(ctx, link, generations, now())
		}
		if err != nil || len(progress.Commands) == 0 {
			return progress, err
		}
		if progress.renewing {
			progress, err = w.dispatchGREHandover(ctx, transport, progress, generations, now)
			if err != nil || progress.Phase == wire.GREActivated && !progress.renewing {
				return progress, err
			}
			continue
		}
		var removalFailures []error
		for _, dispatch := range progress.Commands {
			if err := admitGREDispatch(ctx, transport, dispatch); err != nil {
				if dispatch.Command == wire.GRERemove {
					removalFailures = append(removalFailures, err)
					continue
				}
				if dispatch.Command == wire.GREActivate {
					cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					next, fenceErr := w.abortDispatchedGRE(cleanup, dispatch, time.Now().UTC())
					cancel()
					return next, errors.Join(err, fenceErr)
				}
				return w.failInitialGRE(ctx, dispatch, now(), progress, err)
			}
			next, err := w.DispatchGRE(ctx, transport, dispatch)
			if err != nil {
				if dispatch.Command == wire.GRERemove {
					removalFailures = append(removalFailures, err)
					continue
				}
				return w.failInitialGRE(ctx, dispatch, now(), next, err)
			}
			progress = next
			if next.Phase == wire.GRERemove && dispatch.Command != wire.GRERemove {
				break
			}
		}
		if len(removalFailures) != 0 {
			return progress, errors.Join(removalFailures...)
		}
	}
	return progress, nil
}

func observeGREPair(ctx context.Context, t GREControlPlane, from, to uuid.UUID) (GREGenerations, [2]bool, error) {
	first, leftErr := t.ReadGREGeneration(ctx, from)
	second, rightErr := t.ReadGREGeneration(ctx, to)
	left := leftErr == nil && first.NodeID == from && first.Generation != uuid.Nil
	right := rightErr == nil && second.NodeID == to && second.Generation != uuid.Nil
	g := GREGenerations{From: first.Generation, To: second.Generation}
	if !left || !right || !g.valid() {
		return g, [2]bool{left, right}, fmt.Errorf("observe GRE pair generations: %w", errors.Join(leftErr, rightErr, ErrGREMaterialChanged))
	}
	return g, [2]bool{true, true}, nil
}

func (w *Writer) resumeGREWithoutObservation(ctx context.Context, link uuid.UUID, now time.Time) (GREProgress, error) {
	return w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == uuid.Nil {
			return ErrNoRow
		}
		return s.observe(ctx, q, a, s.Generations, now)
	})
}

func (w *Writer) fenceGREWithoutObservation(ctx context.Context, link uuid.UUID, now time.Time, cause error) (GREProgress, error) {
	progress, err := w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.ID == uuid.Nil {
			return ErrNoRow
		}
		if s.Phase != wire.GRERemove && s.Phase != wire.GRERemoved {
			if s.IntentUntil.IsZero() {
				s.IntentUntil = s.Deadline
			}
			s.Deadline = now
		}
		return s.observe(ctx, q, a, s.Generations, now)
	})
	return progress, errors.Join(cause, err)
}

func (w *Writer) removeReachableGRE(ctx context.Context, t GREControlPlane, link uuid.UUID, observed GREGenerations, up [2]bool, cause error) (GREProgress, error) {
	now := time.Now().UTC()
	progress, err := w.editGREAttempt(ctx, link, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.Phase != wire.GRERemove {
			return ErrGREMaterialChanged
		}
		gens := s.Generations
		if up[0] {
			gens.From = observed.From
		}
		if up[1] {
			gens.To = observed.To
		}
		if !gens.valid() {
			return ErrGREMaterialChanged
		}
		return s.observe(ctx, q, a, gens, now)
	})
	if err != nil {
		return progress, errors.Join(cause, err)
	}
	row, err := sqlcgen.New(w.db).FindGREAllocation(ctx, link)
	if err != nil {
		return progress, errors.Join(cause, err)
	}
	for _, dispatch := range progress.Commands {
		if (dispatch.NodeID == row.FromNodeID && !up[0]) || (dispatch.NodeID == row.ToNodeID && !up[1]) {
			continue
		}
		if err := admitGREDispatch(ctx, t, dispatch); err != nil {
			cause = errors.Join(cause, err)
			continue
		}
		next, err := w.DispatchGRE(ctx, t, dispatch)
		if err == nil {
			progress = next
		}
		cause = errors.Join(cause, err)
	}
	return progress, cause
}
