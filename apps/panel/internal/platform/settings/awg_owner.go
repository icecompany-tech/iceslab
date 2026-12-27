package settings

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

const awgOwnerEnvPrefix = "ICESLAB_AWG_OWNER_"

// AWGOwner holds the isolated owner-service listener and its single AWG target.
type AWGOwner struct {
	DatabaseURL, Listen, CertFile, KeyFile, ClientCAFile string
	ClientSHA256                                         [32]byte
	NodeID, ProfileID, BindingID                         uuid.UUID
	Host                                                 netip.Addr
	Generation3                                          bool
}

// AWGOwnerFromEnv requires explicit owner-service settings and uses the stand
// database guard. Certificate paths are checked lexically without opening them.
func AWGOwnerFromEnv(lookup func(string) (string, bool)) (AWGOwner, error) {
	if lookup == nil {
		return AWGOwner{}, fmt.Errorf("AWG owner environment lookup is required")
	}
	db, err := UserUpdateStandDatabase(lookup)
	if err != nil {
		return AWGOwner{}, err
	}
	get := func(key string) string {
		value, ok := lookup(awgOwnerEnvPrefix + key)
		if !ok {
			return ""
		}
		return value
	}
	cfg := AWGOwner{DatabaseURL: db, Listen: get("LISTEN")}
	addr, err := netip.ParseAddrPort(cfg.Listen)
	if err != nil || addr.String() != cfg.Listen || addr.Port() == 0 ||
		!addr.Addr().IsLoopback() || addr.Addr().Zone() != "" || addr.Addr().Is4In6() {
		return AWGOwner{}, awgOwnerSettingError("LISTEN", "must be a canonical loopback IP and nonzero port")
	}

	paths := []struct {
		key string
		dst *string
	}{
		{"CERT_FILE", &cfg.CertFile},
		{"KEY_FILE", &cfg.KeyFile},
		{"CLIENT_CA_FILE", &cfg.ClientCAFile},
	}
	for i, path := range paths {
		value := get(path.key)
		if !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsRune(value, 0) {
			return AWGOwner{}, awgOwnerSettingError(path.key, "must be an absolute clean path")
		}
		for _, prior := range paths[:i] {
			if value == *prior.dst || (runtime.GOOS == "windows" && strings.EqualFold(value, *prior.dst)) {
				return AWGOwner{}, awgOwnerSettingError(path.key, "must be distinct from the other TLS paths")
			}
		}
		*path.dst = value
	}

	pin := get("CLIENT_SHA256")
	if len(pin) != hex.EncodedLen(len(cfg.ClientSHA256)) || pin != strings.ToLower(pin) {
		return AWGOwner{}, awgOwnerSettingError("CLIENT_SHA256", "must be 64 lowercase hexadecimal digits and nonzero")
	}
	if _, err := hex.Decode(cfg.ClientSHA256[:], []byte(pin)); err != nil || cfg.ClientSHA256 == [32]byte{} {
		return AWGOwner{}, awgOwnerSettingError("CLIENT_SHA256", "must be 64 lowercase hexadecimal digits and nonzero")
	}

	ids := []struct {
		key string
		dst *uuid.UUID
	}{
		{"NODE_ID", &cfg.NodeID},
		{"PROFILE_ID", &cfg.ProfileID},
		{"BINDING_ID", &cfg.BindingID},
	}
	for i, field := range ids {
		raw := get(field.key)
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil || id.String() != raw {
			return AWGOwner{}, awgOwnerSettingError(field.key, "must be a canonical nonzero UUID")
		}
		for _, prior := range ids[:i] {
			if id == *prior.dst {
				return AWGOwner{}, awgOwnerSettingError(field.key, "must be distinct from the other target UUIDs")
			}
		}
		*field.dst = id
	}

	rawHost := get("HOST")
	cfg.Host, err = netip.ParseAddr(rawHost)
	if err != nil || cfg.Host.String() != rawHost || !awgprofile.ValidEndpointIPv4(cfg.Host) {
		return AWGOwner{}, awgOwnerSettingError("HOST", "must be a canonical IPv4 endpoint")
	}
	switch get("GENERATION") {
	case "1":
	case "3":
		cfg.Generation3 = true
	default:
		return AWGOwner{}, awgOwnerSettingError("GENERATION", "must be 1 or 3")
	}
	return cfg, nil
}

func awgOwnerSettingError(key, detail string) error {
	return fmt.Errorf("%s%s %s", awgOwnerEnvPrefix, key, detail)
}
