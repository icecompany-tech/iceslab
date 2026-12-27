package contract

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
)

const (
	AWGDevicesPath              = "/v2/reconcileAWGDevices"
	AWGDeviceSnapshotMaxDevices = 256
)

var ErrInvalidAWGDeviceSnapshot = errors.New("invalid amneziawg device snapshot")

// AWGDeviceSnapshot is the complete versioned multi-device roster for one
// user and binding. Devices must be non-nil so an empty slice is an explicit
// revoke rather than an omitted field.
type AWGDeviceSnapshot struct {
	UserID        string      `json:"userId"`
	ProfileID     string      `json:"profileId"`
	BindingID     string      `json:"bindingId"`
	Version       int64       `json:"version"`
	BindingDigest string      `json:"bindingDigest,omitempty"`
	Devices       []AWGDevice `json:"devices"`
}

type AWGDevice struct {
	DeviceID  string `json:"deviceId"`
	PublicKey string `json:"publicKey"`
	AllowedIP string `json:"allowedIp"`
	PSKSHA256 string `json:"pskSha256,omitempty"`
}

type AWGDeviceSnapshotACK struct {
	OK        bool   `json:"ok"`
	UserID    string `json:"userId"`
	ProfileID string `json:"profileId"`
	BindingID string `json:"bindingId"`
	Version   int64  `json:"version"`
	Digest    string `json:"digest"`
}

func (s AWGDeviceSnapshot) Validate() error {
	if !canonicalUUID(s.UserID) || !canonicalUUID(s.ProfileID) || !canonicalUUID(s.BindingID) ||
		s.Version <= 0 || s.Devices == nil || len(s.Devices) > AWGDeviceSnapshotMaxDevices {
		return ErrInvalidAWGDeviceSnapshot
	}
	if len(s.Devices) == 0 {
		if s.BindingDigest != "" {
			return ErrInvalidAWGDeviceSnapshot
		}
	} else if !validBindingDigest(s.BindingDigest) {
		return ErrInvalidAWGDeviceSnapshot
	}
	seenIDs := make(map[string]struct{}, len(s.Devices))
	seenKeys := make(map[string]struct{}, len(s.Devices))
	seenPSKs := make(map[string]bool, len(s.Devices))
	seenIPs := make(map[string]struct{}, len(s.Devices))
	for _, device := range s.Devices {
		if !canonicalUUID(device.DeviceID) || !validAWGPublicKey(device.PublicKey) || !validAWGIPv4(device.AllowedIP) {
			return ErrInvalidAWGDeviceSnapshot
		}
		if digest := device.PSKSHA256; digest != "" {
			if !ValidAWGPSKDigest(digest) || seenPSKs[digest] {
				return ErrInvalidAWGDeviceSnapshot
			}
			seenPSKs[digest] = true
		}
		if _, ok := seenIDs[device.DeviceID]; ok {
			return ErrInvalidAWGDeviceSnapshot
		}
		if _, ok := seenKeys[device.PublicKey]; ok {
			return ErrInvalidAWGDeviceSnapshot
		}
		if _, ok := seenIPs[device.AllowedIP]; ok {
			return ErrInvalidAWGDeviceSnapshot
		}
		seenIDs[device.DeviceID] = struct{}{}
		seenKeys[device.PublicKey] = struct{}{}
		seenIPs[device.AllowedIP] = struct{}{}
	}
	return nil
}

func AWGDeviceSnapshotDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func validAWGPublicKey(raw string) bool {
	decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
	return err == nil && len(decoded) == 32 && base64.StdEncoding.EncodeToString(decoded) == raw
}

func validAWGIPv4(raw string) bool {
	ip, err := netip.ParseAddr(raw)
	return err == nil && ip.Is4() && !ip.Is4In6() && ip.String() == raw
}

// ValidAWGPSKDigest validates a present key commitment. Raw PSKs stay
// outside both the panel and the agent reconciliation protocol.
func ValidAWGPSKDigest(raw string) bool {
	return validBindingDigest(raw) && raw != strings.Repeat("0", 64)
}

func validBindingDigest(raw string) bool {
	if len(raw) != sha256.Size*2 || raw != strings.ToLower(raw) {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}
