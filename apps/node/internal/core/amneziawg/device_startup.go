package amneziawg

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
)

var errDeviceStartup = errors.New("AWG device journal or scope changed")

const scopeFile = "device-scope.json"

// DeviceScopePresent keeps a missing CLI from silently disabling device
// management on an enrolled node. Use the same path as New.
func DeviceScopePresent(configPath string) bool {
	dir := defaultConfigDir
	if configPath != "" {
		dir = filepath.Dir(configPath)
	}
	_, err := os.Lstat(filepath.Join(dir, scopeFile))
	return !errors.Is(err, os.ErrNotExist)
}

type deviceScope struct {
	Journal   string
	Interface string
	Profiles  map[string]string
}

// PrepareDeviceStartup runs once after loading both slots and before Start.
// Anchor even an empty slot: losing its tombstones must never turn an old
// snapshot into a first grant. A single scope can grow to two disjoint pairs.
func (a *Adapter) PrepareDeviceStartup(profiles map[string]string) error {
	dir := filepath.Dir(a.cfg.ConfigPath)
	path := filepath.Join(dir, scopeFile)
	raw, err := readRetiredFile(path)
	if err != nil {
		return errDeviceStartup
	}
	if !a.cfg.MultiDevice {
		if raw != nil || len(profiles) != 0 {
			return errDeviceStartup
		}
		for _, slot := range a.both() {
			if slot.deviceJournal != "" {
				return errDeviceStartup
			}
		}
		return nil
	}
	if a.v3 == nil || len(profiles) < 1 || len(profiles) > 2 {
		return errDeviceStartup
	}
	scope := deviceScope{Interface: a.cfg.Inbound.Interface, Profiles: profiles}
	if raw != nil {
		var prior deviceScope
		if json.Unmarshal(raw, &prior) != nil || prior.Interface != scope.Interface || prior.Journal == "" || len(prior.Profiles) == 0 {
			return errDeviceStartup
		}
		for binding, profile := range prior.Profiles {
			if profile == "" || profiles[binding] != profile {
				return errDeviceStartup
			}
		}
		scope.Journal = prior.Journal
	}
	for _, slot := range a.both() {
		if (slot.cfg.AwgQuickBin != "" && !slot.privateUnit(context.Background(), slot.cfg.Inbound.Interface)) || !slot.validStartupSlot(scope.Journal, profiles) {
			return errDeviceStartup
		}
	}
	if raw == nil {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return errDeviceStartup
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return errDeviceStartup
		}
		scope.Journal = id.String()
		// Failure partway through enrollment requires inspection. Never
		// overwrite a prior journal with a fresh identifier on retry.
		for _, slot := range a.both() {
			slot.deviceJournal = scope.Journal
			if err := slot.saveState(); err != nil {
				return errDeviceStartup
			}
		}
	}
	next, err := json.Marshal(scope)
	if err != nil {
		return errDeviceStartup
	}
	if string(next) == string(raw) {
		return nil
	}
	return atomicfile.Write(path, next, 0600)
}

func (a *Adapter) validStartupSlot(journal string, profiles map[string]string) bool {
	raw, err := readRetiredFile(a.statePath())
	if err != nil || a.deviceJournal != journal {
		return false
	}
	if raw == nil {
		// Never rewrite a previously configured slot from defaults.
		_, err := os.Lstat(a.cfg.ConfigPath)
		return journal == "" && errors.Is(err, os.ErrNotExist) && !interfaceExists(a.cfg.Inbound.Interface)
	}
	var st savedState
	if json.Unmarshal(raw, &st) != nil || st.DeviceJournal != journal || st.Inbound.Interface != a.cfg.Inbound.Interface ||
		st.InboundID != a.inboundID || len(st.Peers) != len(a.peers) ||
		len(st.MultiVersions) != len(a.multiVersions) || len(st.MultiPeers) != len(a.multiPeers) {
		return false
	}
	if journal == "" && (len(st.MultiVersions)+len(st.MultiPeers)+len(st.RemovalPending)+len(st.DormantVersions)+len(st.MultiBlocked) > 0) {
		return false
	}
	for owner, peers := range st.MultiPeers {
		if len(peers) > 0 && (profiles[st.InboundID] == "" || len(a.multiPeers[owner]) != len(peers)) {
			return false
		}
	}
	return true
}

// Ask the service manager for effective properties. A file on disk is not
// sufficient evidence after overrides or before a daemon reload.
func (a *Adapter) privateUnit(parent context.Context, iface string) bool {
	if a.cfg.SystemctlBin == "" || (iface != "awg0" && iface != V3Interface) {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	out, err := a.cfg.command(ctx, a.cfg.SystemctlBin, "show", "--property=LoadState,StandardOutput,StandardError", "awg-quick@"+iface+".service")
	if err != nil {
		return false
	}
	wanted := map[string]bool{"LoadState=loaded": true, "StandardOutput=null": true, "StandardError=null": true}
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if !wanted[line] {
			return false
		}
		delete(wanted, line)
	}
	return len(wanted) == 0
}
