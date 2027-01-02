package cascades

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

func greRenewalCapabilities(ctx context.Context, transport GREProofPlane, from, to uuid.UUID, protocol string) error {
	facts, err := transport.GRECascadeCapabilities(ctx, []uuid.UUID{from, to})
	if err != nil {
		return fmt.Errorf("read GRE renewal capabilities: %w", err)
	}
	if !grePairCanApply(facts, nodePair{from, to}, protocol) {
		return ErrGREMaterialChanged
	}
	return nil
}

func (w *Writer) dispatchGREHandover(ctx context.Context, transport GREControlPlane, progress GREProgress, gens GREGenerations, now func() time.Time) (GREProgress, error) {
	commands := progress.Commands
	for _, d := range commands {
		next, send, err := w.authorizeGREHandoverDispatch(ctx, d, gens, now())
		if err != nil {
			return w.failGREHandover(ctx, d, now(), err)
		}
		progress = next
		if !send {
			break
		}
		if err := admitGREDispatch(ctx, transport, d); err != nil {
			return w.failGREHandover(ctx, d, now(), err)
		}
		ack, err := transport.SendGRECommand(ctx, d.NodeID, d.GRECommand, d.Deadline)
		if err != nil {
			return w.failGREHandover(ctx, d, now(), err)
		}
		progress, err = w.acceptGREHandoverACK(ctx, d, ack, gens, now())
		if err != nil {
			return w.failGREHandover(ctx, d, now(), err)
		}
		if !progress.renewing {
			break
		}
	}
	return progress, nil
}

func (w *Writer) failGREHandover(ctx context.Context, d GREDispatch, now time.Time, cause error) (GREProgress, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	progress, err := w.abortGREHandover(cleanup, d, now)
	return progress, errors.Join(fmt.Errorf("advance GRE handover: %w", cause), err)
}
