package awgdevices

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	access "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func (d deliveryState) deviceIDs() []uuid.UUID {
	out := make([]uuid.UUID, len(d.Devices))
	for i, v := range d.Devices {
		out[i] = v.DeviceID
	}
	return out
}

// Reservations are immutable. Retain only acknowledged IDs still active for
// this owner and profile. A new device needs explicit delivery even if another
// device of the owner has just been removed.
func (d *deliveryState) restrict(allowed []uuid.UUID) {
	keep := make(map[uuid.UUID]struct{}, len(allowed))
	for _, id := range allowed {
		keep[id] = struct{}{}
	}
	d.Devices = slices.DeleteFunc(d.Devices, func(v Device) bool {
		_, ok := keep[v.DeviceID]
		return !ok
	})
}

// ReconcileDue checks a bounded batch. Claims expire independently of network
// I/O. A crashed process cannot retain a lock or prevent a later sweep. All
// mutations also compare the revision and phase observed before the claim.
func (s *Store) ReconcileDue(ctx context.Context, agent Agent) error {
	if agent == nil {
		return ErrInvalid
	}
	ctx, cancelPass := context.WithTimeout(ctx, 15*time.Second)
	defer cancelPass()
	end, _ := ctx.Deadline()
	var failed error
	for range 128 {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		// Leave unstarted work eligible for the next worker rather than
		// claiming it with no time left for a compensating withdrawal.
		if time.Until(end) <= 2*time.Second {
			return errors.Join(failed, context.DeadlineExceeded)
		}
		row, ok, err := s.claimDue(ctx)
		if err != nil || !ok {
			return errors.Join(failed, err)
		}
		step, cancel := context.WithTimeout(ctx, 12*time.Second)
		err = s.reconcileRow(step, agent, row)
		cancel()
		if err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func (s *Store) reconcileRow(ctx context.Context, agent Agent, row sqlcgen.PanelAwgDelivery) error {
	urgent := row.Phase == "applying" && row.ReductionRequested
	if (!urgent && row.Phase != "active") || len(row.ConfirmedDevices) == 0 || row.BindingDigest == "" {
		return s.withdraw(ctx, agent, row)
	}
	target := Target{NodeID: row.NodeID, BindingID: row.BindingID}
	id := Identity{OwnerID: row.OwnerID, ProfileID: row.ProfileID}
	state, err := s.deliveryState(ctx, target, id, -1, row.ConfirmedDevices, nil)
	if errors.Is(err, access.ErrAWGDeviceAccessDenied) || errors.Is(err, ErrInvalid) {
		return s.withdraw(ctx, agent, row)
	}
	if err != nil {
		return fmt.Errorf("check active AWG delivery: %w", err)
	}
	if state.digest != row.BindingDigest || len(state.Devices) == 0 {
		return s.withdraw(ctx, agent, row)
	}
	if !urgent && slices.Equal(state.deviceIDs(), row.ConfirmedDevices) {
		return nil
	}
	// Reserve the end of this step for an empty, higher-revision
	// withdrawal. Never extend a River job beyond its own deadline.
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 2*time.Second {
		return context.DeadlineExceeded
	}
	applyCtx, cancel := context.WithDeadline(ctx, deadline.Add(-2*time.Second))
	defer cancel()
	state.revision, err = s.claimReduction(applyCtx, row)
	if err != nil {
		return fmt.Errorf("claim AWG reduction: %w", err)
	}
	_, err = s.applyDelivery(applyCtx, ctx, agent, target, id, state)
	return err
}
