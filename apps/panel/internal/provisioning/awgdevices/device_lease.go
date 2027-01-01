package awgdevices

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type DeviceLeaseProbe func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, string) (fleet.LeaseTargetCheck, error)

// EnableDeviceLeases permanently enrolls a fresh, trusted AWG binding.
// It does not change the protocol on an existing delivery or grant access.
func (s *Store) EnableDeviceLeases(ctx context.Context, target Target, profile uuid.UUID, generation3 bool, probe DeviceLeaseProbe) error {
	return s.deviceLeaseMode(ctx, target, profile, generation3, true, probe)
}

// VerifyDeviceLeases checks the current panel selection and live agent.
func (s *Store) VerifyDeviceLeases(ctx context.Context, target Target, profile uuid.UUID, generation3 bool, probe DeviceLeaseProbe) error {
	return s.deviceLeaseMode(ctx, target, profile, generation3, false, probe)
}

func (s *Store) deviceLeaseMode(ctx context.Context, target Target, profile uuid.UUID, generation3, enroll bool, probe DeviceLeaseProbe) error {
	if target.NodeID == uuid.Nil || target.BindingID == uuid.Nil || profile == uuid.Nil || probe == nil {
		return ErrInvalid
	}
	opts := pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly}
	var layout leaseLayout
	err := pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		var err error
		layout, err = leaseTargetLayout(ctx, tx, target, profile, generation3)
		if err != nil || enroll {
			return err
		}
		return requireLeaseMode(ctx, sqlcgen.New(tx), target, profile)
	})
	if err != nil {
		return err
	}
	verify, err := probe(ctx, target.NodeID, profile, target.BindingID, layout.digest)
	if err != nil || verify == nil {
		return ErrConflict
	}
	if enroll {
		opts.AccessMode = pgx.ReadWrite
	}
	return pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		current, err := leaseTargetLayout(ctx, tx, target, profile, generation3)
		if err != nil {
			return err
		}
		if current != layout || verify(ctx, fleet.NewNodes(tx)) != nil {
			return ErrConflict
		}
		q := sqlcgen.New(tx)
		if enroll {
			if err := claimLeaseProtocol(ctx, q, target.NodeID); err != nil {
				return err
			}
			if err := q.EnrollAWGLeaseBinding(ctx, sqlcgen.EnrollAWGLeaseBindingParams{BindingID: target.BindingID, NodeID: target.NodeID, ProfileID: profile}); err != nil {
				return err
			}
		}
		return requireLeaseMode(ctx, q, target, profile)
	})
}

func requireLeaseMode(ctx context.Context, q *sqlcgen.Queries, target Target, profile uuid.UUID) error {
	mode, err := leaseMode(ctx, q, target, profile)
	if err != nil {
		return err
	}
	if !mode {
		return ErrConflict
	}
	return nil
}

// The slots follow the node's fixed awg0,awg3 order, independent of port.
// A probe proves only its target. Capture the other input too so a changed
// sibling cannot be silently accepted while the network call is in flight.
type leaseSlot struct {
	binding, profile uuid.UUID
	digest           string
}
type leaseLayout struct {
	slots  [2]leaseSlot
	digest string
}

func leaseInputs(bindings []catalog.PushedBinding) ([2]catalog.PushedBinding, error) {
	var inputs [2]catalog.PushedBinding
	var keys [2]string
	var pools [2]addressPool
	for _, b := range bindings {
		if b.Protocol != "amneziawg" {
			continue
		}
		i := 0
		if b.AwgProtocol != nil && *b.AwgProtocol != 1 {
			if *b.AwgProtocol != 3 {
				return inputs, ErrInvalid
			}
			i = 1
		}
		var cfg struct{ ServerPublicKey, Subnet string }
		if b.ID == uuid.Nil || b.ProfileID == uuid.Nil || b.ID == b.ProfileID || inputs[i].ID != uuid.Nil ||
			b.Engine != nil && *b.Engine != "amneziawg" || b.Port < 1 || b.Port > 65535 ||
			json.Unmarshal(b.Config, &cfg) != nil || !validPublicKey(cfg.ServerPublicKey) {
			return inputs, ErrInvalid
		}
		pool, ok := peerPool(cfg.Subnet)
		if !ok {
			return inputs, ErrInvalid
		}
		inputs[i], keys[i], pools[i] = b, cfg.ServerPublicKey, pool
	}
	a, b := inputs[0], inputs[1]
	if a.ID != uuid.Nil && b.ID != uuid.Nil && (a.ID == b.ID || a.ProfileID == b.ProfileID || a.ID == b.ProfileID || b.ID == a.ProfileID ||
		a.Port == b.Port || keys[0] == keys[1] || pools[0].network.Overlaps(pools[1].network)) {
		return inputs, ErrInvalid
	}
	return inputs, nil
}

func leaseTargetLayout(ctx context.Context, tx pgx.Tx, target Target, profile uuid.UUID, generation3 bool) (leaseLayout, error) {
	var layout leaseLayout
	bindings, err := catalog.NewPushed(tx).Bindings(ctx, target.NodeID)
	if err != nil {
		return layout, err
	}
	inputs, err := leaseInputs(bindings)
	if err != nil {
		return layout, err
	}
	for i, b := range inputs {
		if b.ID == uuid.Nil {
			continue
		}
		state := deliveryState{binding: b}
		if err := state.loadBindingGeometry(ctx, tx, Target{NodeID: target.NodeID, BindingID: b.ID}); err != nil {
			return layout, err
		}
		digest, err := bindingDigest(b, nil, state.geometry)
		if err != nil {
			return layout, err
		}
		layout.slots[i] = leaseSlot{binding: b.ID, profile: b.ProfileID, digest: digest}
		if b.ID == target.BindingID && b.ProfileID == profile && (i == 1) == generation3 {
			layout.digest = digest
		}
	}
	if layout.digest == "" {
		return layout, ErrInvalid
	}
	return layout, nil
}

func claimLeaseProtocol(ctx context.Context, q *sqlcgen.Queries, node uuid.UUID) error {
	if err := q.ClaimAWGLeaseProtocol(ctx, node); err != nil {
		return err
	}
	ok, err := q.AWGLeaseRequired(ctx, node)
	if err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

func leaseMode(ctx context.Context, q *sqlcgen.Queries, target Target, profile uuid.UUID) (bool, error) {
	ready, err := q.AWGLeaseBinding(ctx, sqlcgen.AWGLeaseBindingParams{BindingID: target.BindingID, NodeID: target.NodeID, ProfileID: profile})
	if ready || err != nil {
		return ready, err
	}
	required, err := q.AWGLeaseRequired(ctx, target.NodeID)
	if required {
		return false, ErrConflict
	}
	return false, err
}

type timedAgent interface {
	ReconcileAWGDeviceLease(context.Context, uuid.UUID, wire.AWGDeviceLease) error
}

type leaseProof struct {
	attempt, previous, until int64
	digest                   string
}

func (p leaseProof) validAt(end *time.Time) bool {
	return p.until > time.Now().Unix() && (end == nil || p.until <= end.Unix())
}

// Store the exact command commitment in the same transaction that reserves
// the revision. No secret or client key is copied into the delivery log.
func (d *deliveryState) stageLease(ctx context.Context, q *sqlcgen.Queries, target Target, id Identity, previous, attempt, capAt int64) error {
	if !d.leased {
		return nil
	}
	end := d.accountEnd
	if capAt > 0 && (end == nil || capAt < end.Unix()) {
		limit := time.Unix(capAt, 0)
		end = &limit
	}
	cmd, err := wire.NewAWGDeviceLease(d.command(target, id), previous, end, time.Now())
	if err != nil {
		return err
	}
	raw, err := json.Marshal(cmd)
	if err != nil {
		return ErrInvalid
	}
	digest := wire.AWGDeviceSnapshotDigest(raw)
	n, err := q.StageAWGLease(ctx, sqlcgen.StageAWGLeaseParams{BindingID: target.BindingID, OwnerID: id.OwnerID,
		Revision: d.revision, Previous: previous, ExpectedAttempt: attempt, Pending: cmd.ExpiresAt, Digest: digest})
	if err != nil {
		return fmt.Errorf("stage AWG device lease: %w", err)
	}
	d.lease = leaseProof{attempt: n, previous: previous, until: cmd.ExpiresAt, digest: digest}
	return nil
}

func sendDelivery(ctx context.Context, agent Agent, node uuid.UUID, snapshot wire.AWGDeviceSnapshot, leased bool, proof leaseProof) error {
	if !leased {
		return agent.ReconcileAWGDevices(ctx, node, snapshot)
	}
	v3, ok := agent.(timedAgent)
	if !ok {
		return ErrInvalid
	}
	cmd := wire.AWGDeviceLease{Snapshot: snapshot, PreviousExpiresAt: proof.previous, ExpiresAt: proof.until}
	if err := cmd.Validate(time.Now()); err != nil {
		return err
	}
	if len(snapshot.Devices) > 0 {
		raw, err := json.Marshal(cmd)
		if err != nil || proof.attempt <= 0 || wire.AWGDeviceSnapshotDigest(raw) != proof.digest {
			return ErrDeliveryChanged
		}
	}
	return v3.ReconcileAWGDeviceLease(ctx, node, cmd)
}

// A sweep never issues a new grant to recover an expired one. Renewals
// keep the roster revision and compare the previous ACK, including the
// attempt number. A reduction cannot extend its predecessor's deadline.
func (s *Store) claimSweep(ctx context.Context, row sqlcgen.PanelAwgDelivery, state *deliveryState, renew bool) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.MarkAWGWriter(ctx); err != nil {
			return fmt.Errorf("declare AWG sweep writer: %w", err)
		}
		var previous, capAt int64
		if renew {
			if !row.Leased || !state.leased || row.Phase != "active" {
				return ErrInvalid
			}
			state.revision = row.Revision
			previous = row.LeaseExpiresAt
		} else {
			rev, err := q.BeginAWGReduction(ctx, sqlcgen.BeginAWGReductionParams{
				BindingID: row.BindingID, OwnerID: row.OwnerID, Revision: row.Revision, ExpectedAttempt: row.LeaseAttempt,
			})
			if err != nil {
				return fmt.Errorf("reserve AWG reduction revision: %w", err)
			}
			state.revision = rev
			capAt = row.LeaseExpiresAt
		}
		return state.stageLease(ctx, q, Target{NodeID: row.NodeID, BindingID: row.BindingID},
			Identity{OwnerID: row.OwnerID, ProfileID: row.ProfileID}, previous, row.LeaseAttempt, capAt)
	})
}
