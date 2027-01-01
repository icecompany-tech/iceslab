package contract

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/google/uuid"
)

// HWIDSnapshot is the policy limit and the sorted device fingerprints from
// the same database snapshot. A present empty DeviceHashes is a known empty set.
type HWIDSnapshot struct {
	Limit        *int32
	DeviceHashes []string
}

// HWIDCheck is the result of checking a device for a valid subscription token.
// Active is zero without a device or under an unlimited policy.
type HWIDCheck struct {
	Status  string
	Active  int
	Limit   *int32
	Touched bool // The authorization committed an update to an existing device.
}

// HWIDDeviceHash fingerprints an exact device identifier within one user's
// scope. The hash is only for equality checks and cannot authorize registration.
func HWIDDeviceHash(userID uuid.UUID, hwid string) string {
	sum := sha256.Sum256([]byte(userID.String() + "\x00" + hwid))
	return hex.EncodeToString(sum[:])
}
