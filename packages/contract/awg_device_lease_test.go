package contract

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func validAWGDeviceLease(now time.Time) AWGDeviceLease {
	return AWGDeviceLease{
		Snapshot:          validAWGDeviceSnapshot(),
		PreviousExpiresAt: 0,
		ExpiresAt:         now.Unix() + 60,
	}
}

func TestAWGDeviceLeaseBounds(t *testing.T) {
	now := time.Unix(1_800_000_000, 987_654_321).In(time.FixedZone("fixture", 3*60*60))
	valid := validAWGDeviceLease(now)
	if err := valid.Validate(now); err != nil {
		t.Fatal(err)
	}

	renewal := valid
	renewal.PreviousExpiresAt = now.Unix() + 10
	renewal.ExpiresAt = now.Unix() + 90
	if err := renewal.Validate(now); err != nil {
		t.Fatalf("valid renewal rejected: %v", err)
	}

	for name, mutate := range map[string]func(*AWGDeviceLease){
		"negative previous expiry": func(lease *AWGDeviceLease) { lease.PreviousExpiresAt = -1 },
		"expiry is zero":           func(lease *AWGDeviceLease) { lease.ExpiresAt = 0 },
		"expiry is not in the future": func(lease *AWGDeviceLease) {
			lease.ExpiresAt = now.Unix()
		},
		"expiry exceeds 120 seconds": func(lease *AWGDeviceLease) {
			lease.ExpiresAt = now.Unix() + 121
		},
		"renewal previous expiry is not in the future": func(lease *AWGDeviceLease) {
			lease.PreviousExpiresAt = now.Unix()
		},
		"renewal previous expiry is not before new expiry": func(lease *AWGDeviceLease) {
			lease.PreviousExpiresAt = now.Unix() + 60
			lease.ExpiresAt = now.Unix() + 60
		},
		"renewal expires before previous expiry": func(lease *AWGDeviceLease) {
			lease.PreviousExpiresAt = now.Unix() + 60
			lease.ExpiresAt = now.Unix() + 30
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			mutate(&candidate)
			if !errors.Is(candidate.Validate(now), ErrInvalidAWGDeviceSnapshot) {
				t.Fatal("accepted invalid AWG device lease bounds")
			}
		})
	}

	empty := valid
	empty.Snapshot.Devices = []AWGDevice{}
	empty.Snapshot.BindingDigest = ""
	empty.PreviousExpiresAt = 0
	empty.ExpiresAt = 0
	if err := empty.Validate(now); err != nil {
		t.Fatalf("empty revoke rejected: %v", err)
	}
	for name, mutate := range map[string]func(*AWGDeviceLease){
		"empty revoke with previous expiry": func(lease *AWGDeviceLease) {
			lease.PreviousExpiresAt = now.Unix() + 10
		},
		"empty revoke with new expiry": func(lease *AWGDeviceLease) {
			lease.ExpiresAt = now.Unix() + 10
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := empty
			mutate(&candidate)
			if !errors.Is(candidate.Validate(now), ErrInvalidAWGDeviceSnapshot) {
				t.Fatal("accepted nonzero expiry on an empty revoke")
			}
		})
	}
}

func TestAWGDeviceLeaseACK(t *testing.T) {
	now := time.Unix(1_800_000_000, 123_456_789).UTC()
	command := validAWGDeviceLease(now)
	raw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	ack := AWGDeviceLeaseACK{
		AWGDeviceSnapshotACK: AWGDeviceSnapshotACK{
			OK:        true,
			UserID:    command.Snapshot.UserID,
			ProfileID: command.Snapshot.ProfileID,
			BindingID: command.Snapshot.BindingID,
			Version:   command.Snapshot.Version,
			Digest:    AWGDeviceSnapshotDigest(raw),
		},
		ExpiresAt: command.ExpiresAt,
	}
	if !ack.Matches(command, raw, now) {
		t.Fatal("valid AWG device lease ACK did not match")
	}

	if ack.Matches(command, append(append([]byte{}, raw...), ' '), now) {
		t.Fatal("ACK accepted a different raw request")
	}
	otherCommand := command
	otherCommand.Snapshot.Version++
	otherRaw, err := json.Marshal(otherCommand)
	if err != nil {
		t.Fatal(err)
	}
	if ack.Matches(otherCommand, otherRaw, now) {
		t.Fatal("ACK accepted a different command")
	}
	if ack.Matches(command, raw, time.Unix(command.ExpiresAt, 0)) {
		t.Fatal("ACK accepted an expired lease")
	}

	for name, mutate := range map[string]func(*AWGDeviceLeaseACK){
		"not ok":        func(candidate *AWGDeviceLeaseACK) { candidate.OK = false },
		"wrong user":    func(candidate *AWGDeviceLeaseACK) { candidate.UserID = "6b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f" },
		"wrong profile": func(candidate *AWGDeviceLeaseACK) { candidate.ProfileID = "7b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f" },
		"wrong binding": func(candidate *AWGDeviceLeaseACK) { candidate.BindingID = "ab2bd3fe-7fa1-4fa9-81c3-9c3803fe836f" },
		"wrong version": func(candidate *AWGDeviceLeaseACK) { candidate.Version++ },
		"wrong digest":  func(candidate *AWGDeviceLeaseACK) { candidate.Digest = strings.Repeat("0", 64) },
		"wrong expiry":  func(candidate *AWGDeviceLeaseACK) { candidate.ExpiresAt++ },
		"expired ACK":   func(candidate *AWGDeviceLeaseACK) { candidate.ExpiresAt = now.Unix() },
		"future ACK":    func(candidate *AWGDeviceLeaseACK) { candidate.ExpiresAt = command.ExpiresAt + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := ack
			mutate(&candidate)
			if candidate.Matches(command, raw, now) {
				t.Fatal("accepted invalid AWG device lease ACK")
			}
		})
	}
}
