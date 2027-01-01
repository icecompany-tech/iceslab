package awgdevices

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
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

func sendDelivery(ctx context.Context, agent Agent, node uuid.UUID, snapshot wire.AWGDeviceSnapshot, leased bool, proof leaseProof) error {
	if !leased {
		if err := agent.ReconcileAWGDevices(ctx, node, snapshot); err != nil {
			return fmt.Errorf("reconcile AWG devices: %w", err)
		}
		return nil
	}
	v3, ok := agent.(timedAgent)
	if !ok {
		return ErrInvalid
	}
	cmd := wire.AWGDeviceLease{Snapshot: snapshot, PreviousExpiresAt: proof.previous, ExpiresAt: proof.until}
	if err := cmd.Validate(time.Now()); err != nil {
		return fmt.Errorf("validate AWG device lease: %w", err)
	}
	if len(snapshot.Devices) > 0 {
		raw, err := json.Marshal(cmd)
		if err != nil || proof.attempt <= 0 || wire.AWGDeviceSnapshotDigest(raw) != proof.digest {
			return ErrDeliveryChanged
		}
	}
	if err := v3.ReconcileAWGDeviceLease(ctx, node, cmd); err != nil {
		return fmt.Errorf("reconcile AWG device lease: %w", err)
	}
	return nil
}
