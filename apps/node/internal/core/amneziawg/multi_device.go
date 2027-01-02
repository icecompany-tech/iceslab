package amneziawg

import (
	"context"
	"errors"
	"net/netip"
	"sort"
	"strings"
)

// UserDevice identifies one independent device of a user on one AWG
// interface. DeviceID is stable across reconciliation; PublicKey and
// AllowedIP are never shared with another device.
type UserDevice struct {
	DeviceID  string
	PublicKey string
	AllowedIP string
	PSKSHA256 string `json:"pskSha256,omitempty"`
}

// UserDeviceSet is the complete, versioned set for one user. Version 1 starts
// an opt-in set; later calls must advance exactly one version. An empty Devices
// slice is an explicit revoke-all operation.
type UserDeviceSet struct {
	UserID  string
	Version uint64
	Devices []UserDevice
}

var (
	ErrMultiDeviceDisabled    = errors.New("amneziawg multi-device mode is disabled")
	ErrMultiDeviceInvalid     = errors.New("invalid amneziawg multi-device set")
	ErrMultiDeviceConflict    = errors.New("amneziawg multi-device key or address collision")
	ErrMultiDeviceVersion     = errors.New("amneziawg multi-device version conflict")
	ErrMultiDeviceNotFound    = errors.New("amneziawg multi-device set or device not found")
	ErrMultiDeviceUnconfirmed = errors.New("amneziawg interface state is not confirmed")
)

// SyncUserDevices atomically replaces one user's complete device set. It is
// opt-in through Config.MultiDevice and leaves AddUser/RemoveUser semantics
// unchanged for legacy callers.
func (a *Adapter) SyncUserDevices(set UserDeviceSet) error {
	return a.syncUserDevices(set, false)
}

// ApplyBindingDeviceSnapshot selects one confirmed binding. A reservation
// alone is not authorization. Callers must separately check the user's grant
// and the relationship between the source profile and this exact binding.
func (a *Adapter) ApplyBindingDeviceSnapshot(bindingID string, set UserDeviceSet) error {
	return a.applyBindingDeviceSnapshot(bindingID, set, "", false)
}

// ApplyUserDeviceSnapshot applies a complete trusted snapshot. Unlike the
// command-shaped SyncUserDevices API, a snapshot may skip revisions that were
// not observed by this node. It still rejects stale revisions and requires an
// exact replay for the current revision.
func (a *Adapter) ApplyUserDeviceSnapshot(set UserDeviceSet) error {
	return a.syncUserDevices(set, true)
}

func (a *Adapter) syncUserDevices(set UserDeviceSet, allowVersionGaps bool) error {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	bound := a.inboundID != "" || a.requiresDeviceLease()
	a.mu.Unlock()
	if bound {
		return ErrMultiDeviceConflict
	}
	return a.syncDevicesLocked(set, allowVersionGaps)
}

// Called with restartMu held through the snapshot, write and retry record.
func (a *Adapter) syncDevicesLocked(set UserDeviceSet, allowVersionGaps bool) error {
	return a.syncDevicesWithReceipt(set, allowVersionGaps, [32]byte{})
}

// Persist an empty v3 request together with its version before sync. If
// the reply is lost, a subsequent retirement can still identify its retry.
func (a *Adapter) syncDevicesWithReceipt(set UserDeviceSet, allowVersionGaps bool, receipt [32]byte) error {
	if !a.cfg.MultiDevice {
		return ErrMultiDeviceDisabled
	}
	if set.UserID == "" || strings.IndexByte(set.UserID, 0) >= 0 || set.Version == 0 {
		return ErrMultiDeviceInvalid
	}
	a.mu.Lock()
	if a.multiBlocked[set.UserID] {
		a.mu.Unlock()
		return ErrMultiDeviceVersion
	}
	if a.inboundUnconfirmed {
		a.mu.Unlock()
		return ErrMultiDeviceUnconfirmed
	}
	if _, legacy := a.peers[set.UserID]; legacy {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	currentVersion := a.multiVersions[set.UserID]
	current := a.multiPeers[set.UserID]
	if currentVersion == set.Version {
		if multiDevicesEqual(current, set.Devices) {
			if a.removalPending[set.UserID] {
				inbound, peers := a.cfg.Inbound, a.sortedConfiguredPeersLocked()
				a.mu.Unlock()
				return a.applyDeviceWithdrawal(set.UserID, inbound, peers)
			}
			dirty := a.multiStateDirty
			a.mu.Unlock()
			for _, peer := range current {
				if _, err := a.resolveDevicePSK(peer); err != nil {
					return err
				}
			}
			if dirty {
				if err := a.saveState(); err != nil {
					return err
				}
				a.mu.Lock()
				a.multiStateDirty = false
				a.mu.Unlock()
			}
			return nil
		}
		a.mu.Unlock()
		return ErrMultiDeviceVersion
	}
	if currentVersion == 0 {
		if !allowVersionGaps && set.Version != 1 {
			a.mu.Unlock()
			return ErrMultiDeviceVersion
		}
	} else if allowVersionGaps {
		if set.Version <= currentVersion {
			a.mu.Unlock()
			return ErrMultiDeviceVersion
		}
	} else if set.Version != currentVersion+1 {
		a.mu.Unlock()
		return ErrMultiDeviceVersion
	}
	// A newer empty set for the same owner may replace the pending set. It
	// authorizes no peers and follows the same write-before-sync path, even
	// when the pending set was already empty. Keep every other update fenced.
	pending := a.pendingDeviceWithdrawalsLocked()
	supersedesPending := len(set.Devices) == 0 && len(pending) == 1 && pending[0] == set.UserID
	if len(pending) != 0 && !supersedesPending {
		a.mu.Unlock()
		return ErrMultiDeviceUnconfirmed
	}
	prepared, err := a.prepareMultiDevicesLocked(set)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	// A replacement can include a grant. Fail it before recording a
	// pending removal if a neighbor cannot be safely rendered.
	if !onlyRemovesDevices(current, set.Devices) && len(prepared) != 0 {
		for owner, neighbors := range a.multiPeers {
			if owner == set.UserID {
				continue
			}
			for _, p := range neighbors {
				if _, err := a.resolveDevicePSK(p); err != nil {
					a.mu.Unlock()
					return err
				}
			}
		}
	}
	oldPeers := cloneMultiPeers(a.multiPeers)
	oldVersions := cloneMultiVersions(a.multiVersions)
	oldConfigured := a.sortedConfiguredPeersLocked()
	if a.multiPeers == nil {
		a.multiPeers = make(map[string]map[string]Peer)
	}
	a.multiPeers[set.UserID] = prepared
	if a.multiVersions == nil {
		a.multiVersions = make(map[string]uint64)
	}
	oldReceipt := a.retiredLeaseRequests[set.UserID]
	if receipt != [32]byte{} && len(set.Devices) == 0 {
		if a.retiredLeaseRequests == nil {
			a.retiredLeaseRequests = make(map[string][32]byte)
		}
		a.retiredLeaseRequests[set.UserID] = receipt
	} else {
		delete(a.retiredLeaseRequests, set.UserID)
	}
	a.multiVersions[set.UserID] = set.Version
	inbound := a.cfg.Inbound
	peers := a.sortedConfiguredPeersLocked()
	// A newer explicit empty snapshot must remain possible after recovery
	// already cleared this owner, even if another owner's key is offline.
	withdrawal := len(prepared) == 0
	for id, peer := range current {
		if wanted, kept := prepared[id]; !kept || wanted != peer {
			withdrawal = true
			break
		}
	}
	if withdrawal {
		a.removalPending[set.UserID] = true
		// A mixed replacement can be persisted before its first successful
		// sync. Never recover that grant from the on-disk config alone.
		delete(a.removalOnly, set.UserID)
		if len(prepared) == 0 || onlyRemovesDevices(current, set.Devices) {
			a.removalOnly[set.UserID] = set.Version
		}
		if a.multiPending == nil {
			a.multiPending = make(map[string]UserDeviceSet)
		}
		a.multiPending[set.UserID] = cloneUserDeviceSet(set)
		delete(a.multiPendingRevoke, set.UserID)
		a.mu.Unlock()
		return a.applyDeviceWithdrawal(set.UserID, inbound, peers)
	}
	a.mu.Unlock()
	if err = a.syncFromSnapshotWithoutState(context.Background(), inbound, peers); err != nil {
		a.mu.Lock()
		a.multiPeers = oldPeers
		a.multiVersions = oldVersions
		if oldReceipt != [32]byte{} {
			a.retiredLeaseRequests[set.UserID] = oldReceipt
		}
		a.mu.Unlock()
		// A missing neighbor's key stopped rendering before any write.
		// There is no live change to roll back or mark unconfirmed.
		if errors.Is(err, ErrDevicePSK) {
			return err
		}
		rollbackErr := a.syncFromSnapshotWithoutState(context.Background(), inbound, oldConfigured)
		if rollbackErr != nil {
			a.mu.Lock()
			a.inboundUnconfirmed = true
			a.mu.Unlock()
		}
		return errors.Join(err, rollbackErr)
	}
	a.mu.Lock()
	a.multiStateDirty = true
	a.mu.Unlock()
	if err := a.saveState(); err != nil {
		return err
	}
	a.mu.Lock()
	a.multiStateDirty = false
	a.mu.Unlock()
	return err
}

// Account withdrawals already use RemovalPending, but block the entire user.
// A device withdrawal keeps the user versioned and the surviving devices live.
func (a *Adapter) pendingDeviceWithdrawalsLocked() []string {
	var ids []string
	for id := range a.removalPending {
		if a.removalPending[id] && a.multiVersions[id] != 0 && !a.multiBlocked[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// Called with restartMu held. Keep the desired roster and replay fence on
// failure. Rolling back to the previous roster could reauthorize a revoked
// peer after a lost kernel response or a failed confirmation write.
func (a *Adapter) applyDeviceWithdrawal(id string, inbound InboundConfig, peers []Peer) error {
	if err := a.saveState(); err != nil {
		return err
	}
	if err := a.writeWithdrawalConfig(inbound, peers); err != nil {
		return err
	}
	if err := a.syncDeviceWithdrawal(context.Background(), inbound.Interface); err != nil {
		return err
	}
	if err := a.confirmRemoval(id); err != nil {
		return err
	}
	a.mu.Lock()
	a.multiStateDirty = false
	a.mu.Unlock()
	return nil
}

// Avoid a full interface bounce for a peer-only withdrawal.
func (a *Adapter) syncDeviceWithdrawal(ctx context.Context, iface string) error {
	if a.cfg.AwgQuickBin == "" {
		return nil
	}
	if a.cfg.AwgBin == "" {
		return ErrMultiDeviceUnconfirmed
	}
	if err := a.syncconf(ctx, iface); err != nil {
		return err
	}
	a.interfaceChanged()
	return nil
}

// RevokeUserDevice removes one device using the next exact version.
func (a *Adapter) RevokeUserDevice(userID, deviceID string, version uint64) error {
	if !a.cfg.MultiDevice {
		return ErrMultiDeviceDisabled
	}
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	if a.inboundID != "" || a.requiresDeviceLease() {
		a.mu.Unlock()
		return ErrMultiDeviceConflict
	}
	current, ok := a.multiPeers[userID]
	currentVersion := a.multiVersions[userID]
	if !ok || currentVersion == 0 {
		a.mu.Unlock()
		return ErrMultiDeviceNotFound
	}
	if version == currentVersion && a.removalPending[userID] && a.multiPendingRevoke[userID] == deviceID {
		pending, exists := a.multiPending[userID]
		if exists && pending.Version == version {
			retry := cloneUserDeviceSet(pending)
			a.mu.Unlock()
			return a.syncDevicesLocked(retry, false)
		}
	}
	if version != currentVersion+1 {
		a.mu.Unlock()
		return ErrMultiDeviceVersion
	}
	if _, ok := current[deviceID]; !ok {
		a.mu.Unlock()
		return ErrMultiDeviceNotFound
	}
	devices := make([]UserDevice, 0, len(current)-1)
	for id, peer := range current {
		if id != deviceID {
			devices = append(devices, UserDevice{DeviceID: id, PublicKey: peer.PublicKey, AllowedIP: peer.AllowedIP, PSKSHA256: peer.PSKSHA256})
		}
	}
	a.mu.Unlock()
	err := a.syncDevicesLocked(UserDeviceSet{UserID: userID, Version: version, Devices: devices}, false)
	if err != nil {
		a.mu.Lock()
		if a.removalPending[userID] && a.multiVersions[userID] == version && a.multiPending[userID].Version == version {
			if a.multiPendingRevoke == nil {
				a.multiPendingRevoke = make(map[string]string)
			}
			a.multiPendingRevoke[userID] = deviceID
		}
		a.mu.Unlock()
	}
	return err
}

// blockDevicesLocked is terminal until an independent access authorization
// protocol exists. A reservation snapshot cannot grant account access.
// Requires restartMu and mu. Even a delayed first snapshot must be refused.
func (a *Adapter) blockDevicesLocked(id string) bool {
	if !a.cfg.MultiDevice || a.cfg.Inbound.PrivateKey == "" || id == "" || a.multiBlocked[id] {
		return false
	}
	a.multiBlocked[id] = true
	delete(a.multiPeers, id)
	delete(a.multiPending, id)
	delete(a.multiPendingRevoke, id)
	return true
}

// RevokeUserDevices removes every device for a user while retaining the
// version in the adapter's state snapshot, so an old set is rejected while
// this state is available. Durable cross-process replay protection belongs to
// the caller's store.
func (a *Adapter) RevokeUserDevices(userID string, version uint64) error {
	return a.SyncUserDevices(UserDeviceSet{UserID: userID, Version: version})
}

func (a *Adapter) prepareMultiDevicesLocked(set UserDeviceSet) (map[string]Peer, error) {
	prepared := make(map[string]Peer, len(set.Devices))
	occupied := a.peersExcludingMultiLocked(set.UserID)
	seenIDs := make(map[string]struct{}, len(set.Devices))
	reduction := onlyRemovesDevices(a.multiPeers[set.UserID], set.Devices)
	protectedKeys := make(map[string]bool)
	for _, peer := range a.multiPeers[set.UserID] {
		if peer.PSKSHA256 != "" {
			protectedKeys[peer.PublicKey] = true
		}
	}
	for _, device := range set.Devices {
		if device.DeviceID == "" || strings.IndexByte(device.DeviceID, 0) >= 0 {
			return nil, ErrMultiDeviceInvalid
		}
		if _, exists := seenIDs[device.DeviceID]; exists {
			return nil, ErrMultiDeviceConflict
		}
		seenIDs[device.DeviceID] = struct{}{}
		peer, err := allocatedPeer(a.cfg.Inbound, device.PublicKey, device.AllowedIP)
		if err != nil {
			return nil, ErrMultiDeviceInvalid
		}
		prefix, parseErr := netip.ParsePrefix(peer.AllowedIP)
		if parseErr != nil || !prefix.Addr().Is4() || prefix.Bits() != 32 || prefix.String() != prefix.Addr().String()+"/32" {
			return nil, ErrMultiDeviceInvalid
		}
		peer.AllowedIP = prefix.String()
		peer.device = true
		peer.PSKSHA256 = device.PSKSHA256
		if peer.PSKSHA256 == "" && (protectedKeys[peer.PublicKey] || a.multiPeers[set.UserID][device.DeviceID].PSKSHA256 != "") {
			return nil, ErrDevicePSK
		}
		if !reduction {
			if _, err := a.resolveDevicePSK(peer); err != nil {
				return nil, err
			}
		}
		key := set.UserID + "\x00" + device.DeviceID
		if a.peerRetirementConflictLocked(key, peer) {
			return nil, ErrMultiDeviceConflict
		}
		if err := peerConflict(occupied, key, peer); err != nil {
			return nil, ErrMultiDeviceConflict
		}
		occupied[key] = peer
		prepared[device.DeviceID] = peer
	}
	return prepared, nil
}

func (a *Adapter) peersExcludingMultiLocked(userID string) map[string]Peer {
	peers := make(map[string]Peer, len(a.peers)+len(a.multiPeers))
	for id, peer := range a.peers {
		peers[id] = peer
	}
	for owner, devices := range a.multiPeers {
		if owner == userID {
			continue
		}
		for deviceID, peer := range devices {
			peers[owner+"\x00"+deviceID] = peer
		}
	}
	return peers
}

func (a *Adapter) sortedConfiguredPeersLocked() []Peer {
	return sortedPeers(a.allPeersLocked())
}

func (a *Adapter) allPeersLocked() map[string]Peer {
	peers := make(map[string]Peer, len(a.peers)+len(a.multiPeers))
	for id, peer := range a.peers {
		peers[id] = peer
	}
	for userID, devices := range a.multiPeers {
		for deviceID, peer := range devices {
			peers[userID+"\x00"+deviceID] = peer
		}
	}
	return peers
}

type ownedPeer struct {
	UserID string
	Peer   Peer
}

func (a *Adapter) ownedPeersLocked() []ownedPeer {
	owned := make([]ownedPeer, 0, len(a.peers)+len(a.multiPeers))
	for userID, peer := range a.peers {
		owned = append(owned, ownedPeer{UserID: userID, Peer: peer})
	}
	for userID, devices := range a.multiPeers {
		for _, peer := range devices {
			owned = append(owned, ownedPeer{UserID: userID, Peer: peer})
		}
	}
	sort.Slice(owned, func(i, j int) bool {
		if owned[i].Peer.AllowedIP == owned[j].Peer.AllowedIP {
			return owned[i].UserID < owned[j].UserID
		}
		return owned[i].Peer.AllowedIP < owned[j].Peer.AllowedIP
	})
	return owned
}

func multiDevicesEqual(current map[string]Peer, wanted []UserDevice) bool {
	if len(current) != len(wanted) {
		return false
	}
	seen := make(map[string]struct{}, len(wanted))
	for _, device := range wanted {
		if _, duplicate := seen[device.DeviceID]; duplicate {
			return false
		}
		seen[device.DeviceID] = struct{}{}
		peer, ok := current[device.DeviceID]
		if !ok || peer.PublicKey != device.PublicKey || peer.AllowedIP != ensureCIDR(device.AllowedIP) || peer.PSKSHA256 != device.PSKSHA256 {
			return false
		}
	}
	return len(seen) == len(current)
}

func cloneMultiPeers(in map[string]map[string]Peer) map[string]map[string]Peer {
	out := make(map[string]map[string]Peer, len(in))
	for userID, devices := range in {
		copyDevices := make(map[string]Peer, len(devices))
		for deviceID, peer := range devices {
			copyDevices[deviceID] = peer
		}
		out[userID] = copyDevices
	}
	return out
}

func cloneMultiVersions(in map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(in))
	for userID, version := range in {
		out[userID] = version
	}
	return out
}

func cloneUserDeviceSet(in UserDeviceSet) UserDeviceSet {
	out := in
	out.Devices = append([]UserDevice(nil), in.Devices...)
	return out
}

// Caller has drained the old binding and holds restartMu and mu. Dormant
// maps are immutable. Switching back restores the old replay fence even
// after process restart. Terminal user withdrawals span all bindings.
func (a *Adapter) swapDeviceVersionsLocked(from, to string) {
	if from == to || !a.cfg.MultiDevice {
		return
	}
	if a.dormantVersions == nil {
		a.dormantVersions = make(map[string]map[string]uint64)
	}
	if len(a.multiVersions) > 0 {
		a.dormantVersions[from] = a.multiVersions
	}
	a.multiVersions = a.dormantVersions[to]
	if a.multiVersions == nil {
		a.multiVersions = make(map[string]uint64)
	}
	delete(a.dormantVersions, to)
	clear(a.multiPeers)
	clear(a.multiPending)
	clear(a.multiPendingRevoke)
}
