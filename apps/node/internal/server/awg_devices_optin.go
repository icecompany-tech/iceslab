package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

var errAWGDevicesOptIn = errors.New("AWG devices opt-in requires a complete scope, a pinned panel and one registered multi-device AWG adapter")

// AWGDevicesConfig admits one or two explicit profile and binding pairs.
type AWGDevicesConfig struct {
	ProfileID uuid.UUID
	BindingID uuid.UUID
	adapter   *amneziawg.Adapter
	second    awgDevicesBinding
}

type awgDevicesBinding struct {
	profileID uuid.UUID
	bindingID uuid.UUID
}

func (b awgDevicesBinding) valid() bool {
	return b.profileID != uuid.Nil && b.bindingID != uuid.Nil
}

func (b awgDevicesBinding) overlaps(other awgDevicesBinding) bool {
	return b.profileID == other.profileID || b.bindingID == other.bindingID ||
		b.profileID == other.bindingID || b.bindingID == other.profileID
}

func (c AWGDevicesConfig) bindings() [2]awgDevicesBinding {
	return [2]awgDevicesBinding{{profileID: c.ProfileID, bindingID: c.BindingID}, c.second}
}

func (c AWGDevicesConfig) valid() bool {
	first := c.bindings()[0]
	return c.adapter != nil && first.valid() &&
		(c.second == (awgDevicesBinding{}) || c.second.valid() && !first.overlaps(c.second))
}

// NewAWGDevicesConfig constructs the adapter with an explicit MultiDevice
// setting. Callers use Adapter to register that same instance in Config.Adapters.
func NewAWGDevicesConfig(profileID, bindingID uuid.UUID, cfg amneziawg.Config, logger *slog.Logger) (*AWGDevicesConfig, error) {
	if profileID == uuid.Nil || bindingID == uuid.Nil || !cfg.MultiDevice || logger == nil {
		return nil, errAWGDevicesOptIn
	}
	return &AWGDevicesConfig{ProfileID: profileID, BindingID: bindingID, adapter: amneziawg.New(cfg, logger)}, nil
}

// WithSecondBinding returns a copy admitting a second, disjoint pair on the same adapter.
func (c *AWGDevicesConfig) WithSecondBinding(profileID, bindingID uuid.UUID) (*AWGDevicesConfig, error) {
	second := awgDevicesBinding{profileID: profileID, bindingID: bindingID}
	if c == nil || c.second != (awgDevicesBinding{}) || !second.valid() {
		return nil, errAWGDevicesOptIn
	}
	next := *c
	next.second = second
	if !next.valid() {
		return nil, errAWGDevicesOptIn
	}
	return &next, nil
}

// Adapter is the instance shared with normal binding and peer reconciliation.
func (c *AWGDevicesConfig) Adapter() *amneziawg.Adapter {
	return c.adapter
}

func (s *Server) configureAWGDevices(cfg AWGDevicesConfig) error {
	pin, err := hex.DecodeString(s.cfg.Payload.PanelClientFingerprint)
	if !cfg.valid() || err != nil || len(pin) != sha256.Size {
		return errAWGDevicesOptIn
	}
	registered := false
	for _, candidate := range s.cfg.Adapters {
		if candidate == nil {
			return errAWGDevicesOptIn
		}
		if core.IsAbsent(candidate) || candidate.Name() != cfg.adapter.Name() || candidate.Engine() != cfg.adapter.Engine() {
			continue
		}
		if registered || candidate != cfg.adapter {
			return errAWGDevicesOptIn
		}
		registered = true
	}
	if !registered {
		return errAWGDevicesOptIn
	}
	s.awgDevices = s.awgDevicesReconcileHandler(cfg.bindings(), cfg.adapter)
	return nil
}
