package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

var errAWGStartup = errors.New("invalid AWG device settings")

type deviceKeys interface {
	Lookup(string) (string, error)
	Close() error
}

type startupAWG struct {
	adapter  *amneziawg.Adapter
	devices  *server.AWGDevicesConfig
	keys     deviceKeys
	profiles map[string]string
}

func (a *startupAWG) close() {
	if a.keys != nil {
		_ = a.keys.Close()
		a.keys = nil
	}
}

func configureStartupAWG(logger *slog.Logger, panelPin string, cfg amneziawg.Config) (*startupAWG, error) {
	raw, enabled := os.LookupEnv("NODE_AWG_DEVICES")
	dir, configured := os.LookupEnv("NODE_AWG_DEVICE_KEY_DIR")
	digest, pinned := os.LookupEnv("NODE_AWG_DEVICE_NFT_SHA256")
	iface, leased := os.LookupEnv("NODE_AWG_DEVICE_LEASE_INTERFACE")
	if pinned != leased || leased && (!enabled || !configured || iface == "" || digest == "") {
		return nil, errAWGStartup
	}
	if !enabled && !configured {
		if _, err := os.Stat(cfg.AwgBin); err != nil {
			if amneziawg.DeviceScopePresent(cfg.ConfigPath) {
				return nil, errAWGStartup
			}
			return &startupAWG{}, nil
		}
		return &startupAWG{adapter: amneziawg.New(cfg, logger)}, nil
	}

	for _, name := range []string{"AMNEZIAWG_BIN", "AMNEZIAWG_QUICK_BIN", "SYSTEMCTL_BIN", "AMNEZIAWG_INTERFACE"} {
		if value, set := os.LookupEnv(name); set && value == "" {
			return nil, errAWGStartup
		}
	}
	pairs, ok := parseDeviceBindings(raw)
	pin, err := hex.DecodeString(panelPin)
	if !ok || leased && (len(pairs) == 2) != (iface == "awg0,awg3") || dir == "" || err != nil || len(pin) != sha256.Size || strings.Trim(panelPin, "0") == "" {
		return nil, errAWGStartup
	}
	// Only these managed units (awg0 and its awg3 sibling) have the
	// bootstrap's privacy drop-ins for the systemctl fallback.
	if cfg.Inbound.Interface != "awg0" {
		return nil, errAWGStartup
	}
	for _, path := range []string{cfg.AwgBin, cfg.AwgQuickBin, cfg.SystemctlBin} {
		info, err := os.Stat(path)
		if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return nil, errAWGStartup
		}
	}
	keys, err := openDeviceKeys(dir)
	if err != nil {
		return nil, errAWGStartup
	}
	cfg.MultiDevice, cfg.DevicePSK = true, keys.Lookup
	devices, err := server.NewAWGDevicesConfig(pairs[0][0], pairs[0][1], cfg, logger)
	if err == nil && len(pairs) == 2 {
		devices, err = devices.WithSecondBinding(pairs[1][0], pairs[1][1])
	}
	if err == nil && leased {
		devices, err = devices.WithManagedDeviceLeases(iface, digest)
	}
	if err != nil {
		_ = keys.Close()
		return nil, errAWGStartup
	}
	profiles := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		profiles[pair[1].String()] = pair[0].String()
	}
	return &startupAWG{adapter: devices.Adapter(), devices: devices, keys: keys, profiles: profiles}, nil
}

// NODE_AWG_DEVICES contains one or two profile:binding UUID pairs. Each
// identifier has exactly one meaning across both generations.
func parseDeviceBindings(raw string) ([][2]uuid.UUID, bool) {
	if len(raw) != 73 && len(raw) != 147 {
		return nil, false
	}
	var pairs [][2]uuid.UUID
	seen := make(map[uuid.UUID]bool)
	for _, pair := range strings.SplitN(raw, ",", 3) {
		profile, binding, ok := strings.Cut(pair, ":")
		if !ok || len(pairs) == 2 {
			return nil, false
		}
		var ids [2]uuid.UUID
		for i, field := range []string{profile, binding} {
			id, err := uuid.Parse(field)
			if err != nil || id == uuid.Nil || id.String() != field || seen[id] {
				return nil, false
			}
			ids[i], seen[id] = id, true
		}
		pairs = append(pairs, ids)
	}
	return pairs, true
}
