package amneziawg

import (
	"errors"
	"os"
	"strings"
)

// A missing local key must block new grants but must not prevent removing
// an unrelated peer. Reuse only exact, already installed peer blocks with
// the same public key, address and PSK fingerprint under the same interface.
// No new peer, setting, secret or command is accepted from the file.
func (a *Adapter) writeWithdrawalConfig(inbound InboundConfig, peers []Peer) error {
	err := a.writeConfigOnly(inbound, peers)
	if !errors.Is(err, ErrDevicePSK) {
		return err
	}
	if !a.onlyPendingRemovals() {
		return ErrDevicePSK
	}
	info, statErr := os.Lstat(a.cfg.ConfigPath)
	if statErr != nil || info.Mode() != 0600 {
		return ErrDevicePSK
	}
	old, readErr := os.ReadFile(a.cfg.ConfigPath)
	if readErr != nil {
		return ErrDevicePSK
	}
	defer clear(old)
	desired, renderErr := renderConfigWithPSK(inbound, peers, func(p Peer) (string, error) {
		if p.PSKSHA256 != "" && !devicePSKIndependent(p.PSKSHA256, inbound.PrivateKey, p.PublicKey) {
			return "", ErrDevicePSK
		}
		return p.PSKSHA256, nil
	})
	if renderErr != nil {
		return ErrDevicePSK
	}
	const sep = "\n[Peer]\n"

	raw := strings.Split(string(old), sep)
	want := strings.Split(desired, sep)
	if len(raw) < len(want) || raw[0] != want[0] {
		return ErrDevicePSK
	}
	blocks := make(map[string]string, len(want)-1)
	for _, block := range want[1:] {
		blocks[block] = ""
	}
	for _, original := range raw[1:] {
		projection, err := fingerprintPSKConfig([]byte(original))
		if err != nil {
			continue
		} // May be the very peer being discarded.
		block := string(projection)
		clear(projection)
		if previous, needed := blocks[block]; needed {
			if previous != "" {
				return ErrDevicePSK
			}
			blocks[block] = original
		}
	}
	for i, block := range want[1:] {
		original, ok := blocks[block]
		if !ok || original == "" {
			return ErrDevicePSK
		}
		want[i+1] = original
		delete(blocks, block)
	}
	return writeConfig(a.cfg.ConfigPath, strings.Join(want, sep))
}

// A strict subset can survive the loss of a retained peer's secret source.
// Do not authorize a new device or a key replacement on this path.
func onlyRemovesDevices(current map[string]Peer, devices []UserDevice) bool {
	if len(devices) >= len(current) {
		return false
	}
	for _, d := range devices {
		p, ok := current[d.DeviceID]
		if !ok || p.PublicKey != d.PublicKey || p.AllowedIP != ensureCIDR(d.AllowedIP) || p.PSKSHA256 != d.PSKSHA256 {
			return false
		}
	}
	return true
}

// Old journals have no evidence that a nonempty pending roster is a
// contraction. They need the real provider until superseded by a full revoke.
func (a *Adapter) onlyPendingRemovals() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, pending := range a.removalPending {
		if !pending || a.multiBlocked[id] {
			continue
		}
		version := a.multiVersions[id]
		if version == 0 || a.removalOnly[id] != version {
			return false
		}
	}
	return true
}

// Called under restartMu. If a mixed replacement cannot be reconstructed,
// withdraw its whole owner at the journaled revision. An old grant can never
// replay as a success. The panel can send a newer snapshot after startup.
// Keep independently proven reductions and other owners unchanged.
func (a *Adapter) discardUnconfirmedReplacements(pending []string) []Peer {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range pending {
		version := a.multiVersions[id]
		if a.removalOnly[id] == version {
			continue
		}
		delete(a.multiPeers, id)
		delete(a.multiPending, id)
		delete(a.multiPendingRevoke, id)
		a.removalOnly[id] = version
	}
	return a.sortedConfiguredPeersLocked()
}
