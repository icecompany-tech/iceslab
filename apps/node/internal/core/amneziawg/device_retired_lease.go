package amneziawg

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"strings"
)

// An empty command can arrive after the inbound itself was retired.
// Require the exact closed binding, a tombstoned owner and no interface
// or config. Only advance the withdrawal receipt. Never recreate the link.
// Caller holds restartMu.
func (a *Adapter) confirmRetiredWithdrawal(ctx context.Context, binding string, set UserDeviceSet, timing DeviceLeaseTiming) error {
	if ctx.Err() != nil || set.Devices == nil || len(set.Devices) != 0 || set.Version == 0 || set.UserID == "" || strings.IndexByte(set.UserID, 0) >= 0 ||
		timing.Request == [32]byte{} || timing.Previous != 0 || timing.Expires != 0 || timing.ReceiptOnly {
		return ErrMultiDeviceInvalid
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	v := a.deviceLaunch
	id := set.UserID
	if !v.prepared || v.lost || v.gate != nil || binding != v.binding || binding != a.deviceLeaseBinding || a.deviceLeaseMismatch ||
		a.inboundID != "" || a.pendingBinding != "" || a.inboundUnconfirmed || a.cfg.Inbound.PrivateKey != "" || a.started || a.retiredConfigDigest == "" ||
		len(a.peers) != 0 || len(a.multiPeers) != 0 || !a.multiBlocked[id] || a.multiVersions[id] == 0 || a.deviceJournal == "" || !deviceLinkAbsent(v.iface) {
		return ErrMultiDeviceUnconfirmed
	}
	if _, err := os.Lstat(a.cfg.ConfigPath); !os.IsNotExist(err) {
		return ErrMultiDeviceUnconfirmed
	}
	marker, err := readRetiredFile(a.statePath() + ".lease")
	if err != nil || string(marker) != binding {
		return ErrMultiDeviceUnconfirmed
	}
	raw, err := readRetiredFile(a.statePath())
	var disk savedState
	if err != nil || json.Unmarshal(raw, &disk) != nil || disk.DeviceJournal != a.deviceJournal || disk.DeviceLeaseBinding != binding ||
		disk.RetiredConfigDigest != a.retiredConfigDigest || disk.Inbound.Interface != v.iface || disk.Inbound.PrivateKey != "" || disk.InboundID != "" ||
		disk.InboundUnconfirmed || disk.PendingBinding != "" || len(disk.Peers) != 0 || len(disk.MultiPeers) != 0 || !disk.MultiBlocked[id] ||
		!maps.Equal(disk.MultiVersions, a.multiVersions) || !maps.Equal(disk.RetiredLeaseRequests, a.retiredLeaseRequests) {
		return ErrMultiDeviceUnconfirmed
	}
	version := a.multiVersions[id]
	if set.Version < version || set.Version == version && a.retiredLeaseRequests[id] != timing.Request {
		return ErrMultiDeviceVersion
	}
	if set.Version > version {
		if disk.RetiredLeaseRequests == nil {
			disk.RetiredLeaseRequests = make(map[string][32]byte)
		}
		disk.RetiredLeaseRequests[id] = timing.Request
		disk.MultiVersions[id] = set.Version
		delete(disk.RemovalPending, id)
		delete(disk.RemovalOnly, id)
		if err := a.writeState(disk); err != nil {
			return err
		}
		a.retiredLeaseRequests = disk.RetiredLeaseRequests
		a.multiVersions[id] = set.Version
		delete(a.removalPending, id)
		delete(a.removalOnly, id)
	}
	if !deviceLinkAbsent(v.iface) || ctx.Err() != nil {
		return ErrMultiDeviceUnconfirmed
	}
	return nil
}
