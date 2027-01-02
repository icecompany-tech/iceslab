package awgdevices

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type Target struct{ NodeID, BindingID uuid.UUID }

// Agent verifies the node identity and acknowledgement of the exact command.
// ReconcileDue may send live leases and pending withdrawals concurrently.
type Agent interface {
	ReconcileAWGDevices(context.Context, uuid.UUID, wire.AWGDeviceSnapshot) error
}

var ErrDeliveryChanged = errors.New("AWG device delivery changed during reconciliation")

type deliveryState struct {
	Snapshot
	proof      *OwnerIssue
	geometry   *awgprofile.Geometry3
	parameters ClientParameters
	selected   Device
	binding    catalog.PushedBinding
	digest     string
	revision   int64
	accountEnd *time.Time
	leased     bool
	lease      leaseProof
}

func (d deliveryState) matches(b deliveryState) bool {
	return slices.Equal(d.Devices, b.Devices) &&
		d.digest == b.digest && slices.Equal(d.binding.Config, b.binding.Config) &&
		slices.Equal(d.binding.Overrides, b.binding.Overrides)
}

func (d deliveryState) command(target Target, id Identity) wire.AWGDeviceSnapshot {
	devices := make([]wire.AWGDevice, 0, len(d.Devices))
	for _, v := range d.Devices {
		devices = append(devices, wire.AWGDevice{DeviceID: v.DeviceID.String(), PublicKey: v.PublicKey, AllowedIP: v.PeerIP.String(), PSKSHA256: v.PSKSHA256})
	}
	return wire.AWGDeviceSnapshot{UserID: id.OwnerID.String(), ProfileID: id.ProfileID.String(), BindingID: target.BindingID.String(), Version: d.revision, BindingDigest: d.digest, Devices: devices}
}

// ConfirmDevice adds only the requested device to the acknowledged roster.
// It requires an authenticated owner and a trusted target. No DB
// transaction is held over the network. A completed result is a point-in-time
// decision for the requested device only, never a reusable authorization.
func (s *Store) ConfirmDevice(ctx context.Context, agent Agent, target Target, id Identity) (Device, error) {
	state, err := s.confirm(ctx, agent, target, id, nil)
	return state.selected, err
}

func (s *Store) confirm(ctx context.Context, agent Agent, target Target, id Identity, proof *OwnerIssue) (deliveryState, error) {
	if !id.valid() || agent == nil || target.NodeID == uuid.Nil || target.BindingID == uuid.Nil {
		return deliveryState{}, ErrInvalid
	}
	// Bound the entire attempt, including ACK contention, well before the
	// two-minute abandoned-apply sweep. Compensation can take another 10s.
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	state, err := s.deliveryState(ctx, target, id, 0, nil, proof, 0)
	if err != nil {
		return deliveryState{}, err
	}
	return s.applyDelivery(ctx, context.WithoutCancel(ctx), agent, target, id, state, nil)
}

// An in-flight change may narrow the acknowledged set, but cannot attach a
// reservation created after authorization. Background reductions use the same
// transport, fresh post-ACK check, and compensation as explicit delivery.
func (s *Store) applyDelivery(ctx, recoveryCtx context.Context, agent Agent, target Target, id Identity, state deliveryState, pending chan<- sqlcgen.PanelAwgDelivery) (deliveryState, error) {
	var err error
	for attempt := 0; ; attempt++ {
		allowed := state.deviceIDs()
		err = sendDelivery(ctx, agent, target.NodeID, state.command(target, id), state.leased, state.lease)
		if err == nil {
			var after deliveryState
			after, err = s.acceptDelivery(ctx, target, id, state, allowed)
			// A cancelled or expired owner request after a successful
			// COMMIT must still fence exactly this revision below.
			if err == nil && ((state.proof != nil && (!state.proof.fresh() || ctx.Err() != nil)) ||
				(state.leased && (!state.lease.validAt(after.accountEnd) || ctx.Err() != nil))) {
				err = ErrInvalid
			}
			if err == nil {
				if attempt != 0 {
					return deliveryState{}, ErrDeliveryChanged
				}
				return after, nil
			}
			// A revoked sibling must disappear without bouncing the other
			// peers. Refresh once. An overlapping request still gets no grant.
			if errors.Is(err, ErrDeliveryChanged) && attempt == 0 && state.Version != after.Version && state.digest == after.digest {
				var next deliveryState
				next, err = s.deliveryState(ctx, target, id, state.revision, allowed, state.proof, state.lease.until)
				if err == nil {
					sameBinding := next.digest == state.digest
					state = next
					if len(next.Devices) > 0 && sameBinding {
						continue
					}
					err = ErrDeliveryChanged
				}
			}
		}
		// A timeout can mean the command was already applied. Fence it even
		// when the initiating request was cancelled. Pending removal survives
		// a crash and blocks new grants until confirmed.
		cleanup, cancel := context.WithTimeout(recoveryCtx, 10*time.Second)
		revokeErr := s.fenceAndWithdraw(cleanup, agent, sqlcgen.PanelAwgDelivery{
			BindingID: target.BindingID, OwnerID: id.OwnerID, ProfileID: id.ProfileID,
			NodeID: target.NodeID, Revision: state.revision, Phase: "applying", Leased: state.leased, LeaseAttempt: state.lease.attempt,
		}, true, pending)
		cancel()
		return deliveryState{}, errors.Join(fmt.Errorf("confirm AWG device: %w", err), revokeErr)
	}
}

// WithdrawAccess is called by trusted access reconciliation on a grant loss.
// Reservations are retained. A later grant must have a higher agent revision.
func (s *Store) WithdrawAccess(ctx context.Context, agent Agent, target Target, owner, profile uuid.UUID) error {
	if agent == nil || target.NodeID == uuid.Nil || target.BindingID == uuid.Nil || owner == uuid.Nil || profile == uuid.Nil {
		return ErrInvalid
	}
	row, err := sqlcgen.New(s.pool).ReadAWGDelivery(ctx, sqlcgen.ReadAWGDeliveryParams{BindingID: target.BindingID, OwnerID: owner})
	if err != nil {
		return fmt.Errorf("read AWG delivery: %w", err)
	}
	if row.NodeID != target.NodeID || row.ProfileID != profile {
		return ErrInvalid
	}
	if row.Phase == "withdrawn" {
		return nil
	}
	return s.withdraw(ctx, agent, row)
}

func (s *Store) withdraw(ctx context.Context, agent Agent, row sqlcgen.PanelAwgDelivery) error {
	return s.fenceAndWithdraw(ctx, agent, row, false, nil)
}

// If the response to COMMIT was lost, the original applying revision might
// already be active. Fence either outcome atomically, never a newer revision.
// A normal sweep still requires the exact phase read when it claimed the row.
func (s *Store) fenceWithdrawal(ctx context.Context, row *sqlcgen.PanelAwgDelivery, includeCommitted bool) error {
	if row.Phase != "withdrawing" {
		revision, err := sqlcgen.New(s.pool).FenceAWGDelivery(ctx, sqlcgen.FenceAWGDeliveryParams{
			BindingID: row.BindingID, OwnerID: row.OwnerID, Revision: row.Revision, Phase: row.Phase, IncludeCommitted: includeCommitted, ExpectedAttempt: row.LeaseAttempt,
		})
		if err != nil {
			return fmt.Errorf("fence AWG delivery: %w", err)
		}
		row.Revision = revision
		row.Phase = "withdrawing"
	}
	return nil
}

func (s *Store) fenceAndWithdraw(ctx context.Context, agent Agent, row sqlcgen.PanelAwgDelivery, includeCommitted bool, pending chan<- sqlcgen.PanelAwgDelivery) error {
	if err := s.fenceWithdrawal(ctx, &row, includeCommitted); err != nil {
		return err
	}
	// Scheduled live deliveries have a separate withdrawal worker. This
	// includes compensation after a lost ACK. Direct requests and retries
	// still wait for the node here. One claim queues at most one row.
	if pending != nil {
		pending <- row
		return nil
	}
	err := sendDelivery(ctx, agent, row.NodeID, wire.AWGDeviceSnapshot{
		UserID: row.OwnerID.String(), ProfileID: row.ProfileID.String(), BindingID: row.BindingID.String(),
		Version: row.Revision, Devices: []wire.AWGDevice{},
	}, row.Leased, leaseProof{})
	if err != nil {
		return fmt.Errorf("withdraw AWG device set: %w", err)
	}
	return finishDelivery(ctx, sqlcgen.New(s.pool), row.BindingID, row.OwnerID, row.Revision, "withdrawing", []uuid.UUID{}, "", leaseProof{attempt: row.LeaseAttempt})
}

func finishDelivery(ctx context.Context, q *sqlcgen.Queries, binding, owner uuid.UUID, revision int64, phase string, devices []uuid.UUID, digest string, proof leaseProof) error {
	n, err := q.FinishAWGDelivery(ctx, sqlcgen.FinishAWGDeliveryParams{BindingID: binding, OwnerID: owner, Revision: revision, Phase: phase, ConfirmedDevices: devices, BindingDigest: digest, ExpectedAttempt: proof.attempt, ExpectedUntil: proof.until, ExpectedDigest: proof.digest})
	if err != nil {
		return fmt.Errorf("finish AWG delivery: %w", err)
	}
	if n != 1 {
		return ErrDeliveryChanged
	}
	return nil
}

// RetryWithdrawals also retires abandoned applies after the recovery timeout.
func (s *Store) RetryWithdrawals(ctx context.Context, agent Agent) error {
	if agent == nil {
		return ErrInvalid
	}
	rows, err := sqlcgen.New(s.pool).PendingAWGWithdrawals(ctx)
	if err != nil {
		return fmt.Errorf("list pending AWG withdrawals: %w", err)
	}
	var failed error
	for _, row := range rows {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		failed = errors.Join(failed, s.withdraw(ctx, agent, row))
	}
	return failed
}
