package cascades

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// greInitialRetry permits one fresh attempt after a transport interruption in
// prepare or probe. Revision is zero until both peers confirm withdrawal.
type greInitialRetry struct {
	Revision int64
}

func (w *Writer) failInitialGRE(ctx context.Context, dispatch GREDispatch, now time.Time, progress GREProgress, cause error) (GREProgress, error) {
	refused := errors.Is(cause, fleet.ErrGREAgentRefused)
	if !GREProductionAdmitted || !initialGREPhase(dispatch.Command) || !refused && !retryableGREInterruption(cause) {
		return progress, cause
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	next, err := w.editGREAttempt(cleanup, dispatch.LinkID, now, func(ctx context.Context, q *sqlcgen.Queries, a GREAllocation, s *greAttemptState) error {
		if s.Phase != dispatch.Command || s.Handover != nil || a.Withdrawn || a != s.Allocation ||
			(!refused && s.TopologyVersion.IsZero()) || s.Revision != a.Revision || !s.matchesGREDispatch(dispatch) {
			return ErrGREMaterialChanged
		}
		if refused {
			s.InitialRetry = nil
			s.Restart = false
		} else if s.InitialRetry == nil {
			s.InitialRetry = &greInitialRetry{}
		}
		if s.IntentUntil.IsZero() {
			s.IntentUntil = s.Deadline
		}
		s.Deadline = now
		return s.observe(ctx, q, a, s.Generations, now)
	})
	if err != nil {
		return progress, errors.Join(cause, err)
	}
	return next, cause
}

func initialGREPhase(phase wire.GREPhase) bool {
	return phase == wire.GREPrepare || phase == wire.GREProbe
}

// A generic agent refusal can also be an admission or proof rejection.
func retryableGREInterruption(err error) bool {
	return !errors.Is(err, context.Canceled) && (errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF))
}

func checkGREInitialRetryPlan(ctx context.Context, tx cascadeTx, q *sqlcgen.Queries, a GREAllocation, s greAttemptState) (bool, error) {
	version, err := greHandoverTopology(ctx, tx, q, a)
	if err != nil || version.IsZero() || !version.Equal(s.TopologyVersion) {
		return false, err
	}
	// A new attempt must satisfy fresh admission, including assigned user
	// policies, even though an incumbent renewal may keep serving plain.
	parts, err := NewDBStore(tx).Parts(ctx, []uuid.UUID{a.CascadeID})
	if err != nil {
		return false, err
	}
	p := parts[a.CascadeID]
	if currentGRELinkProtocol(p, a) != s.linkProtocol() {
		return false, nil
	}
	scope := grePolicyScope{cascade: a.CascadeID, direction: p.Directions[0].ID,
		pair: nodePair{a.From, a.To}, entryProtocol: materialString(p.Positions[0].EntryProtocol)}
	if err := checkGREPolicies(ctx, q, scope, map[string]any{"underlay": "gre"}); err != nil {
		var refusal *CapabilityError
		if errors.As(err, &refusal) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// A failed fresh admission consumes the reservation. Compare the exact
// tombstone and allocation revision so an explicit later edit wins.
func (w *Writer) cancelGREInitialRetry(ctx context.Context, a GREAllocation, previous greAttemptState) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := w.editGREAttempt(cleanup, a.LinkID, time.Now().UTC(), func(ctx context.Context, q *sqlcgen.Queries, current GREAllocation, s *greAttemptState) error {
		if current != a || s.ID != previous.ID || s.Phase != wire.GRERemoved ||
			s.InitialRetry == nil || s.InitialRetry.Revision != a.Revision {
			return nil
		}
		count, err := q.WithdrawGREPair(ctx, sqlcgen.WithdrawGREPairParams{LinkID: a.LinkID, ExpectedRevision: a.Revision})
		if err != nil {
			return fmt.Errorf("cancel GRE initial retry: %w", err)
		}
		if count != 1 {
			return ErrGREMaterialChanged
		}
		s.InitialRetry = nil
		return nil
	})
	return err
}
