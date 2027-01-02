package snapshot

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// A bounded part keeps a large device roster within the NDJSON line limit.
// A nil header identifies a producer that did not read the device table.
const deviceChunkSize = 512

type deviceHeader struct {
	Limit *int32 `json:"limit"`
	Count int    `json:"count"`
}

type devicePart struct {
	Kind   string   `json:"kind"`
	UserID string   `json:"userId"`
	Offset int      `json:"offset"`
	Hashes []string `json:"hashes"`
}

func deviceHeaderFor(s *contract.HWIDSnapshot) *deviceHeader {
	if s == nil {
		return nil
	}
	return &deviceHeader{Limit: s.Limit, Count: len(s.DeviceHashes)}
}

func validDeviceHashes(list []string, last string) bool {
	for _, h := range list {
		if len(h) != 64 || h <= last || strings.Trim(h, "0123456789abcdef") != "" {
			return false
		}
		last = h
	}
	return true
}

func writeDevices(enc *json.Encoder, user contract.UserRecord) error {
	if user.HWID == nil {
		return nil
	}
	list := user.HWID.DeviceHashes
	if !slices.IsSorted(list) {
		list = slices.Clone(list)
		slices.Sort(list)
	}
	if !validDeviceHashes(list, "") {
		return fmt.Errorf("%w: invalid device fingerprints", ErrBroken)
	}
	for i := 0; i < len(list); i += deviceChunkSize {
		p := devicePart{Kind: "userDevicePart", UserID: user.ID, Offset: i, Hashes: list[i:min(i+deviceChunkSize, len(list))]}
		if err := enc.Encode(p); err != nil {
			return fmt.Errorf("device part: %w", err)
		}
	}
	return nil
}

func readDevices(line []byte, users []contract.UserRecord, remaining int) (int, error) {
	var p devicePart
	if remaining <= 0 || len(users) == 0 || json.Unmarshal(line, &p) != nil {
		return 0, fmt.Errorf("%w: unexpected device part", ErrBroken)
	}
	u := &users[len(users)-1]
	if u.HWID == nil || u.ID != p.UserID || p.Offset != len(u.HWID.DeviceHashes) || len(p.Hashes) != min(remaining, deviceChunkSize) {
		return 0, fmt.Errorf("%w: inconsistent device part", ErrBroken)
	}
	last := ""
	if p.Offset > 0 {
		last = u.HWID.DeviceHashes[p.Offset-1]
	}
	if !validDeviceHashes(p.Hashes, last) {
		return 0, fmt.Errorf("%w: invalid device fingerprints", ErrBroken)
	}
	u.HWID.DeviceHashes = append(u.HWID.DeviceHashes, p.Hashes...)
	return remaining - len(p.Hashes), nil
}
