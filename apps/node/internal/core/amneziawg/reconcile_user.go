package amneziawg

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

// CoversAWGSelection binds the address fields to the actual applied IDs on
// the corresponding generation. A 3.1-only adapter cannot attest to 1.x.
func (a *Adapter) CoversAWGSelection(ids []string, want1, want3 bool) bool {
	if a.v3 == nil {
		return false
	}
	selected := func(x *Adapter) bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.inboundID != "" && slices.Contains(ids, x.inboundID)
	}
	if selected(a) != want1 || selected(a.v3) != want3 {
		return false
	}
	count := 0
	if want1 {
		count++
	}
	if want3 {
		count++
	}
	return count == len(ids)
}

// One kernel interface per generation, one /32 per user. A successful write
// includes the disk snapshot and a fresh read of the interface's public state.
func (a *Adapter) SetUserAccess(user core.User, ids []string, recover bool) error {
	selected := 0
	var failed error
	for _, x := range a.both() {
		on, err := x.reconcilePeer(user, ids, recover, false)
		if on {
			selected++
		}
		failed = errors.Join(failed, err)
	}
	if selected != len(ids) {
		failed = errors.Join(failed, errors.New("unknown WireGuard binding"))
	}
	return failed
}

// UserAccessMatches is the read-only check for an existing revision receipt.
func (a *Adapter) UserAccessMatches(user core.User, ids []string) bool {
	selected := 0
	for _, x := range a.both() {
		on, err := x.reconcilePeer(user, ids, false, true)
		if err != nil {
			return false
		}
		if on {
			selected++
		}
	}
	return selected == len(ids)
}

func (a *Adapter) reconcilePeer(user core.User, ids []string, recover, checkOnly bool) (bool, error) {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	return a.reconcilePeerLocked(user, ids, recover, checkOnly)
}

func (a *Adapter) reconcilePeerLocked(user core.User, ids []string, recover, checkOnly bool) (bool, error) {
	a.mu.Lock()
	in := a.cfg.Inbound
	on := a.inboundID != "" && slices.Contains(ids, a.inboundID)
	if in.PrivateKey == "" {
		a.mu.Unlock()
		err := a.reconcileRetiredPeer(user.UserID, checkOnly)
		if on {
			return true, errors.Join(err, errRetiredState)
		}
		return false, err
	}
	var desired Peer
	var invalid error
	if on {
		raw := user.AmneziaWGAllowedIP
		if in.Interface == V3Interface {
			raw = user.AmneziaWGAllowedIP3
		}
		if _, versioned := a.multiVersions[user.UserID]; versioned || a.requiresDeviceLease() {
			invalid = ErrMultiDeviceConflict
		} else {
			desired, invalid = allocatedPeer(in, user.AmneziaWGPublicKey, raw)
		}
		if invalid == nil && a.peerRetirementConflictLocked(user.UserID, desired) {
			a.mu.Unlock()
			return on, errPeerRetirementUnconfirmed
		}
		if invalid == nil {
			invalid = peerConflict(a.allPeersLocked(), user.UserID, desired)
		}
		if a.inboundUnconfirmed {
			invalid = errors.New("WireGuard binding is not confirmed")
		}
	}
	current, had := a.peers[user.UserID]
	wanted := on && invalid == nil
	changedPeer := had != wanted || wanted && current != desired
	retiring, pending := a.peerRetirements[user.UserID]
	var baseline [][]Peer
	if len(a.peerRetirements) != 0 {
		baseline = append(baseline, a.sortedConfiguredPeersLocked())
	}
	if pending && (checkOnly || !retiring.valid(in, a.inboundID) || a.cfg.AwgBin == "" || a.cfg.AwgQuickBin == "") {
		a.mu.Unlock()
		return on, errPeerRetirementUnconfirmed
	}
	if pending && changedPeer {
		// Do not overwrite an unresolved retirement with evidence from a
		// later grant. Close the earlier transition on this binding first.
		peers := a.sortedConfiguredPeersLocked()
		a.mu.Unlock()
		if err := a.saveState(); err != nil {
			return on, err
		}
		if err := a.writeConfigOnly(in, peers); err != nil {
			return on, err
		}
		if err := a.finishPeerRetirement(in, user.UserID, retiring, peers); err != nil {
			return on, err
		}
		a.mu.Lock()
		pending = false
	}
	multiRemoved := false
	if !on && a.cfg.MultiDevice && user.UserID != "" {
		if checkOnly && (!a.multiBlocked[user.UserID] || a.removalPending[user.UserID] || len(a.multiPeers[user.UserID]) != 0) {
			a.mu.Unlock()
			return false, errors.New("WireGuard device withdrawal is unconfirmed")
		}
		if !checkOnly {
			if a.deviceLeaseBinding != "" {
				a.mu.Unlock()
				if err := a.closeDeviceOwner(user.UserID); err != nil {
					return false, err
				}
				a.mu.Lock()
			}
			multiRemoved = a.blockDevicesLocked(user.UserID) || a.removalPending[user.UserID]
			if multiRemoved {
				a.removalPending[user.UserID] = true
			}
		}
	}
	changed := changedPeer || multiRemoved
	if checkOnly && (invalid != nil || changed) {
		a.mu.Unlock()
		return on, errors.New("WireGuard peer scope changed")
	}
	if changed && had && sharedPeerKey(a.allPeersLocked(), user.UserID, current.PublicKey) {
		// A legacy shared key would still authenticate as the other user.
		// Keep its ownership evidence until the operator rotates the keys.
		a.mu.Unlock()
		return on, errors.New("WireGuard peer key has multiple owners")
	}
	if changedPeer && had && (!wanted || current.PublicKey != desired.PublicKey) {
		retiring = peerRetirement{BindingID: a.inboundID, Old: current, Prior: a.sortedConfiguredPeersLocked()}
		if !retiring.valid(in, a.inboundID) {
			a.mu.Unlock()
			return on, errPeerRetirementUnconfirmed
		}
		a.peerRetirements[user.UserID] = retiring
		pending = true
	}
	if changed {
		if wanted {
			a.peers[user.UserID] = desired
		} else {
			delete(a.peers, user.UserID)
		}
	}
	peers := a.sortedConfiguredPeersLocked()
	a.mu.Unlock()

	iface := in.withDefaults().Interface
	managed := a.cfg.AwgBin != "" && a.cfg.AwgQuickBin != ""
	finishRetirement := func() error {
		if !pending {
			return nil
		}
		return a.finishPeerRetirement(in, user.UserID, retiring, peers)
	}
	if !pending && !changed && wanted && managed && len(a.peerRetirements) != 0 {
		// Another owner's failed transition does not invalidate this grant
		// if an exact known table still contains the unchanged peer.
		var alternatives [][]Peer
		for _, table := range a.retirementPeerTables(in) {
			if slices.ContainsFunc(table, func(p Peer) bool {
				return p.PublicKey == desired.PublicKey && p.AllowedIP == desired.AllowedIP
			}) {
				alternatives = append(alternatives, table)
			}
		}
		return on, a.verifyPeerDeviceBound(in, peers, true, false, alternatives...)
	}
	if !checkOnly && (changed || recover || pending) {
		if pending {
			// The desired roster and the old key must survive a crash before
			// either the launch config or the live peer table is touched.
			if err := a.saveState(); err != nil {
				return on, err
			}
		}
		// Persist even a down interface's revocation for its next bring-up.
		if !wanted && changed {
			if err := a.writeWithdrawalConfig(in, peers); err != nil {
				return on, err
			}
			if err := a.saveState(); err != nil {
				return on, err
			}
		} else if pending {
			if err := a.writeConfigOnly(in, peers); err != nil {
				return on, err
			}
		} else if err := a.writeConfigSnapshot(in, peers); err != nil {
			return on, err
		}
		if managed {
			// A peer-only failure must not bounce all the other subscribers.
			if err := a.syncconf(context.Background(), iface, baseline...); err != nil {
				if wanted || !peerInterfaceAbsent(iface) {
					return on, errors.Join(errors.New("WireGuard peer synchronization failed"), finishRetirement())
				}
			} else {
				a.interfaceChanged()
			}
		}
	}
	if managed {
		if err := a.verifyPeerDeviceBound(in, peers, wanted || pending, !wanted); err != nil {
			return on, errors.Join(err, invalid, finishRetirement())
		}
	} else if wanted || !peerInterfaceAbsent(iface) {
		return on, errors.New("WireGuard management tools unavailable")
	}
	if pending {
		if err := a.clearPeerRetirements(user.UserID); err != nil {
			return on, err
		}
	}
	if multiRemoved {
		return on, a.confirmRemoval(user.UserID)
	}
	return on, invalid
}

func (a *Adapter) verifyPeerDevice(in InboundConfig, peers []Peer, granted bool) error {
	return a.verifyPeerDeviceBound(in, peers, granted, !granted)
}

func (a *Adapter) verifyPeerDeviceBound(in InboundConfig, peers []Peer, requireBinding, allowAbsent bool, alternatives ...[]Peer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	iface := in.withDefaults().Interface
	read := func(field string) (string, error) {
		out, err := a.cfg.command(ctx, a.cfg.AwgBin, "show", iface, field)
		if err != nil {
			return "", errors.New("cannot read WireGuard interface state")
		}
		return strings.TrimSpace(string(out)), nil
	}
	rows, err := read("allowed-ips")
	if err != nil {
		if allowAbsent && peerInterfaceAbsent(iface) {
			return nil
		}
		return err
	}
	if requireBinding {
		key, err := base64.StdEncoding.DecodeString(in.PrivateKey)
		if err != nil {
			return errors.New("invalid WireGuard interface key")
		}
		secret, err := ecdh.X25519().NewPrivateKey(key)
		if err != nil {
			return errors.New("invalid WireGuard interface key")
		}
		publicKey, err := read("public-key")
		if err != nil || publicKey != base64.StdEncoding.EncodeToString(secret.PublicKey().Bytes()) {
			return errors.New("WireGuard interface key does not match the binding")
		}
		port, err := read("listen-port")
		if err != nil || port != strconv.Itoa(in.withDefaults().ListenPort) {
			return errors.New("WireGuard interface port does not match the binding")
		}
	}
	if !peerTableMatches(rows, peers) && !slices.ContainsFunc(alternatives, func(table []Peer) bool { return peerTableMatches(rows, table) }) {
		return errors.New("WireGuard peer table does not match the requested scope")
	}
	return nil
}

// An unreadable or unmounted sysfs cannot establish that a peer is gone.
var peerInterfaceAbsent = func(iface string) bool {
	if _, err := os.Stat("/sys/class/net/lo"); err != nil {
		return false
	}
	_, err := os.Stat("/sys/class/net/" + iface)
	return errors.Is(err, os.ErrNotExist)
}

func allocatedPeer(in InboundConfig, key, address string) (Peer, error) {
	p := Peer{PublicKey: key, AllowedIP: ensureCIDR(address)}
	encoded, err := base64.StdEncoding.Strict().DecodeString(key)
	if in.PrivateKey == "" || validatePeer(p) != nil || err != nil || base64.StdEncoding.EncodeToString(encoded) != key {
		return Peer{}, errors.New("missing or invalid WireGuard peer credentials")
	}
	host, err := netip.ParsePrefix(p.AllowedIP)
	subnet, subnetErr := netip.ParsePrefix(in.Address)
	if err != nil || subnetErr != nil || !host.Addr().Is4() || host.Bits() != 32 || !subnet.Contains(host.Addr()) || host.Addr() == subnet.Addr() || host.Addr() == subnet.Masked().Addr() || !subnet.Contains(host.Addr().Next()) {
		return Peer{}, errors.New("address is not an allocatable WireGuard /32 in this binding")
	}
	return p, nil
}

func sharedPeerKey(peers map[string]Peer, id, key string) bool {
	decoded, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return true
	}
	for owner, peer := range peers {
		if owner == id {
			continue
		}
		other, err := base64.StdEncoding.DecodeString(peer.PublicKey)
		if err != nil || bytes.Equal(decoded, other) {
			return true
		}
	}
	return false
}

func peerConflict(peers map[string]Peer, id string, p Peer) error {
	host, err := netip.ParsePrefix(p.AllowedIP)
	if err != nil {
		return errors.New("invalid WireGuard peer address")
	}
	if sharedPeerKey(peers, id, p.PublicKey) {
		return errors.New("WireGuard peer key already in use")
	}
	for owner, other := range peers {
		if owner == id {
			continue
		}
		otherIP, err := netip.ParsePrefix(other.AllowedIP)
		if err != nil || otherIP.Overlaps(host) {
			return errors.New("WireGuard peer key or address already in use")
		}
	}
	return nil
}

func peerTableMatches(rows string, peers []Peer) bool {
	pending := make(map[string]string, len(peers))
	for _, p := range peers {
		if _, dup := pending[p.PublicKey]; dup {
			return false
		}
		pending[p.PublicKey] = p.AllowedIP
	}
	for line := range strings.SplitSeq(rows, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || fields[1] != pending[fields[0]] {
			return false
		}
		delete(pending, fields[0])
	}
	return len(pending) == 0
}
