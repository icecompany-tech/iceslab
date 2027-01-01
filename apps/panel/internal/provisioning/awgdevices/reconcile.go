package awgdevices

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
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
	// Keep a slow retry off the renewal path. Reserve one claim for
	// each lane, then share the remaining slots in this pass.
	const batch = 128
	var spare atomic.Int32
	spare.Store(batch - 2)
	pending := make(chan sqlcgen.PanelAwgDelivery, batch)
	done := make(chan error, 2)
	go func() {
		defer close(pending)
		done <- s.reconcileLane(ctx, agent, pending, &spare)
	}()
	go func() {
		done <- s.reconcileLane(ctx, agent, nil, &spare)
	}()

	// Authorization may have been revoked while the row still looked
	// active. Its new revision is durable before it enters pending. Always
	// drain or join both workers before releasing the shared transport.
	var failed error
	for row := range pending {
		if ctx.Err() != nil {
			failed = errors.Join(failed, ctx.Err())
			break
		}
		step, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := s.withdraw(step, agent, row)
		cancel()
		failed = errors.Join(failed, err)
	}
	return errors.Join(failed, <-done, <-done)
}

func (s *Store) reconcileLane(ctx context.Context, agent Agent, pending chan<- sqlcgen.PanelAwgDelivery, spare *atomic.Int32) error {
	end, _ := ctx.Deadline()
	var failed error
	for first := true; first || spare.Add(-1) >= 0; first = false {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		// Leave unstarted work eligible for the next worker rather than
		// claiming it with no time left for a compensating withdrawal.
		if time.Until(end) <= 2*time.Second {
			return errors.Join(failed, context.DeadlineExceeded)
		}
		row, ok, err := s.claimDue(ctx, pending != nil)
		if err != nil || !ok {
			spare.Add(1)
			return errors.Join(failed, err)
		}
		step, cancel := context.WithTimeout(ctx, 12*time.Second)
		err = s.reconcileRow(step, agent, row, pending)
		cancel()
		if err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

func (s *Store) reconcileRow(ctx context.Context, agent Agent, row sqlcgen.PanelAwgDelivery, pending chan<- sqlcgen.PanelAwgDelivery) error {
	withdraw := func() error {
		return s.fenceAndWithdraw(ctx, agent, row, false, pending)
	}
	urgent := row.Phase == "applying" && row.ReductionRequested
	if (!urgent && row.Phase != "active") || len(row.ConfirmedDevices) == 0 || row.BindingDigest == "" {
		return withdraw()
	}
	target := Target{NodeID: row.NodeID, BindingID: row.BindingID}
	id := Identity{OwnerID: row.OwnerID, ProfileID: row.ProfileID}
	if row.Leased && row.LeaseExpiresAt <= time.Now().Unix() {
		return withdraw()
	}
	state, err := s.deliveryState(ctx, target, id, -1, row.ConfirmedDevices, nil, 0)
	if errors.Is(err, access.ErrAWGDeviceAccessDenied) || errors.Is(err, ErrInvalid) {
		return withdraw()
	}
	if err != nil {
		return fmt.Errorf("check active AWG delivery: %w", err)
	}
	if state.digest != row.BindingDigest || len(state.Devices) == 0 || state.leased != row.Leased ||
		row.Leased && state.accountEnd != nil && state.accountEnd.Unix() < row.LeaseExpiresAt {
		return withdraw()
	}
	renew := !urgent && slices.Equal(state.deviceIDs(), row.ConfirmedDevices)
	if renew {
		if !row.Leased || row.LeaseExpiresAt >= time.Now().Unix()+120 ||
			state.accountEnd != nil && state.accountEnd.Unix() == row.LeaseExpiresAt {
			return nil
		}
	}
	// Reserve the end of this step for an empty, higher-revision
	// withdrawal. Never extend a River job beyond its own deadline.
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 2*time.Second {
		return context.DeadlineExceeded
	}
	applyCtx, cancel := context.WithDeadline(ctx, deadline.Add(-2*time.Second))
	defer cancel()
	if err := s.claimSweep(applyCtx, row, &state, renew); err != nil {
		return fmt.Errorf("claim AWG sweep: %w", err)
	}
	_, err = s.applyDelivery(applyCtx, ctx, agent, target, id, state, pending)
	return err
}
