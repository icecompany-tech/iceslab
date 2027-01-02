package contract

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func validAWGDeviceSnapshot() AWGDeviceSnapshot {
	return AWGDeviceSnapshot{
		UserID:        "7b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		ProfileID:     "8b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		BindingID:     "9b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		Version:       3,
		BindingDigest: strings.Repeat("a", 64),
		Devices: []AWGDevice{{
			DeviceID:  "ab2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
			PublicKey: "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			AllowedIP: "10.66.66.42",
		}},
	}
}

func TestAWGDeviceSnapshotPSKCommitments(t *testing.T) {
	cmd := validAWGDeviceSnapshot()
	digest := strings.Repeat("e", 64)
	cmd.Devices[0].PSKSHA256 = digest
	if cmd.Validate() != nil {
		t.Fatal("valid commitment refused")
	}
	for _, bad := range []string{"invalid", strings.ToUpper(digest), strings.Repeat("0", 64), digest[:63]} {
		cmd.Devices[0].PSKSHA256 = bad
		if !errors.Is(cmd.Validate(), ErrInvalidAWGDeviceSnapshot) {
			t.Fatal("malformed commitment accepted")
		}
	}
	cmd.Devices[0].PSKSHA256 = digest
	cmd.Devices = append(cmd.Devices, AWGDevice{DeviceID: uuid.NewString(), PublicKey: "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", AllowedIP: "10.66.66.43"})
	if cmd.Validate() != nil {
		t.Fatal("mixed roster refused")
	}
	cmd.Devices[1].PSKSHA256 = digest
	if !errors.Is(cmd.Validate(), ErrInvalidAWGDeviceSnapshot) {
		t.Fatal("duplicate commitment accepted")
	}
}

func TestAWGDeviceSnapshotValidation(t *testing.T) {
	valid := validAWGDeviceSnapshot()
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*AWGDeviceSnapshot){
		"uppercase user UUID": func(s *AWGDeviceSnapshot) { s.UserID = strings.ToUpper(s.UserID) },
		"zero binding UUID":   func(s *AWGDeviceSnapshot) { s.BindingID = uuid.Nil.String() },
		"zero version":        func(s *AWGDeviceSnapshot) { s.Version = 0 },
		"nil devices":         func(s *AWGDeviceSnapshot) { s.Devices = nil },
		"ipv6":                func(s *AWGDeviceSnapshot) { s.Devices[0].AllowedIP = "2001:db8::1" },
		"CIDR":                func(s *AWGDeviceSnapshot) { s.Devices[0].AllowedIP = "10.66.66.42/32" },
		"noncanonical IPv4":   func(s *AWGDeviceSnapshot) { s.Devices[0].AllowedIP = "010.66.66.42" },
		"short public key":    func(s *AWGDeviceSnapshot) { s.Devices[0].PublicKey = "BA==" },
		"raw base64": func(s *AWGDeviceSnapshot) {
			key, _ := base64.StdEncoding.DecodeString(s.Devices[0].PublicKey)
			s.Devices[0].PublicKey = base64.RawStdEncoding.EncodeToString(key)
		},
		"duplicate device": func(s *AWGDeviceSnapshot) {
			s.Devices = append(s.Devices, s.Devices[0])
		},
		"duplicate key": func(s *AWGDeviceSnapshot) {
			copy := s.Devices[0]
			copy.DeviceID = "bb2bd3fe-7fa1-4fa9-81c3-9c3803fe836f"
			copy.AllowedIP = "10.66.66.43"
			s.Devices = append(s.Devices, copy)
		},
		"duplicate IP": func(s *AWGDeviceSnapshot) {
			copy := s.Devices[0]
			copy.DeviceID = "bb2bd3fe-7fa1-4fa9-81c3-9c3803fe836f"
			copy.PublicKey = "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
			s.Devices = append(s.Devices, copy)
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := valid
			mutate(&candidate)
			if !errors.Is(candidate.Validate(), ErrInvalidAWGDeviceSnapshot) {
				t.Fatal("accepted invalid AWG device snapshot")
			}
		})
	}
	tooMany := valid
	tooMany.Devices = make([]AWGDevice, 257)
	if !errors.Is(tooMany.Validate(), ErrInvalidAWGDeviceSnapshot) {
		t.Fatal("accepted more than 256 devices")
	}
	empty := valid
	empty.Devices = []AWGDevice{}
	empty.BindingDigest = ""
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty revoke rejected: %v", err)
	}
	empty.BindingDigest = strings.Repeat("a", 64)
	if !errors.Is(empty.Validate(), ErrInvalidAWGDeviceSnapshot) {
		t.Fatal("empty revoke accepted a binding digest")
	}
	badDigest := valid
	badDigest.BindingDigest = strings.Repeat("A", 64)
	if !errors.Is(badDigest.Validate(), ErrInvalidAWGDeviceSnapshot) {
		t.Fatal("uppercase binding digest accepted")
	}
}

func TestAWGDeviceSnapshotDigestUsesRawJSONBytes(t *testing.T) {
	command := validAWGDeviceSnapshot()
	raw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	if len(AWGDeviceSnapshotDigest(raw)) != 64 || AWGDeviceSnapshotDigest(raw) == AWGDeviceSnapshotDigest(append(raw, ' ')) {
		t.Fatal("digest is not a lowercase SHA-256 of the raw request")
	}
}
