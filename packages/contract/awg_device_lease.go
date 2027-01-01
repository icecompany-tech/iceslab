package contract

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"time"
)

// AWGDeviceLeasePath is deliberately separate: an agent must never silently
// accept a timed grant as an indefinite v2 snapshot.
const AWGDeviceLeasePath = "/v3/reconcileAWGDevices"

// Both cutoffs are Unix seconds. One snapshot covers a single owner and
// binding, so every device in it is subject to the same account deadline.
type AWGDeviceLease struct {
	Snapshot          AWGDeviceSnapshot `json:"snapshot"`
	PreviousExpiresAt int64             `json:"previousExpiresAt"`
	ExpiresAt         int64             `json:"expiresAt"`
}

// NewAWGDeviceLease is used after a fresh authorization. It never rounds a
// subscriber's end time up. A withdrawal carries neither a lease nor a CAS.
func NewAWGDeviceLease(snapshot AWGDeviceSnapshot, previous int64, accountEnd *time.Time, now time.Time) (AWGDeviceLease, error) {
	cmd := AWGDeviceLease{Snapshot: snapshot, PreviousExpiresAt: previous}
	if len(snapshot.Devices) > 0 {
		cmd.ExpiresAt = now.Unix() + 120
		if accountEnd != nil {
			cmd.ExpiresAt = min(cmd.ExpiresAt, accountEnd.Unix())
		}
	}
	if err := cmd.Validate(now); err != nil {
		return AWGDeviceLease{}, err
	}
	return cmd, nil
}

func (s AWGDeviceLease) Validate(now time.Time) error {
	if s.PreviousExpiresAt != 0 && s.PreviousExpiresAt <= now.Unix() {
		return ErrInvalidAWGDeviceSnapshot
	}
	return s.ValidateDelivery(now)
}

// ValidateDelivery permits a delayed receipt query for a previously
// committed renewal. New commands must pass Validate before dispatch.
func (s AWGDeviceLease) ValidateDelivery(now time.Time) error {
	if err := s.Snapshot.Validate(); err != nil {
		return err
	}
	if len(s.Snapshot.Devices) == 0 {
		if s.PreviousExpiresAt != 0 || s.ExpiresAt != 0 {
			return ErrInvalidAWGDeviceSnapshot
		}
		return nil
	}
	start := now.Unix()
	if start <= 0 || s.ExpiresAt <= start || s.ExpiresAt > start+120 ||
		s.PreviousExpiresAt != 0 && (s.PreviousExpiresAt < 0 || s.PreviousExpiresAt >= s.ExpiresAt || s.ExpiresAt-s.PreviousExpiresAt >= 120) {
		return ErrInvalidAWGDeviceSnapshot
	}
	for _, peer := range s.Snapshot.Devices {
		ip, err := netip.ParseAddr(peer.AllowedIP)
		if err != nil || !ip.Is4() || !ip.IsPrivate() {
			return ErrInvalidAWGDeviceSnapshot
		}
	}
	return nil
}

type AWGDeviceLeaseACK struct {
	AWGDeviceSnapshotACK
	ExpiresAt int64 `json:"expiresAt"`
}

// Matches checks the original request bytes as well as the authorization
// window at receipt time. The caller first verifies the exact JSON keys.
func (ack AWGDeviceLeaseACK) Matches(cmd AWGDeviceLease, raw []byte, now time.Time) bool {
	snapshot := cmd.Snapshot
	if !ack.OK || ack.UserID != snapshot.UserID || ack.BindingID != snapshot.BindingID ||
		ack.ProfileID != snapshot.ProfileID || ack.Version != snapshot.Version ||
		ack.ExpiresAt != cmd.ExpiresAt || cmd.ValidateDelivery(now) != nil {
		return false
	}
	exact, err := json.Marshal(cmd)
	return err == nil && bytes.Equal(raw, exact) && ack.Digest == AWGDeviceSnapshotDigest(raw)
}
