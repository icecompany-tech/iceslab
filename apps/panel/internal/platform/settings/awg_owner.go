package settings

import (
	"encoding/hex"
	"fmt"
	"net/netip"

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
	Generation3, RequireLease                            bool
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
	cfg := AWGOwner{DatabaseURL: db}
	if v, set := lookup(awgOwnerEnvPrefix + "REQUIRE_LEASE"); set {
		if v != "1" {
			return AWGOwner{}, awgOwnerSettingError("REQUIRE_LEASE", "must be 1 when set")
		}
		cfg.RequireLease = true
	}
	listener, err := readPrivateAWG(get, awgOwnerSettingError)
	if err != nil {
		return AWGOwner{}, err
	}
	cfg.Listen, cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile = listener.Listen, listener.CertFile, listener.KeyFile, listener.ClientCAFile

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
