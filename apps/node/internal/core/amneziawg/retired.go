package amneziawg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
)

var errRetiredState = errors.New("cannot verify retired WireGuard configuration")

func configDigest(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// Capture the digest from the geometry and key we accepted, independently of
// the file that awg-quick might load. Called with restartMu and mu held.
func (a *Adapter) stageRetirementLocked() error {
	st := a.stateLocked()
	config, err := readRetiredFile(a.cfg.ConfigPath)
	if err != nil {
		return err
	}
	if st.Inbound.PrivateKey != "" {
		expected, err := renderConfigWithPSK(st.Inbound, sortedPeers(savedPeerMap(st)), func(peer Peer) (string, error) {
			return peer.PSKSHA256, nil
		})
		if err != nil {
			return errRetiredState
		}
		st.RetiredConfigDigest = configDigest([]byte(expected))
		if config != nil {
			// Verify ownership without a lookup, which may already have
			// removed the keys. Pin the exact bytes before unlinking the file.
			projection, err := fingerprintPSKConfig(config)
			if err != nil || !bytes.Equal(projection, []byte(expected)) {
				return errRetiredState
			}
			st.RetiredConfigDigest = configDigest(config)
		}
	}
	if config != nil && configDigest(config) != st.RetiredConfigDigest {
		return errRetiredState
	}
	if st.Inbound.PrivateKey == "" {
		// An earlier attempt already committed the inactive state.
		return nil
	}
	// The saved digest still describes the old file. Retire all versioned
	// peers together with this binding so no keyless startup can restore them.
	for id := range st.MultiVersions {
		st.MultiBlocked[id] = true
	}
	st.MultiPeers = nil
	st.Inbound.PrivateKey = ""
	if err := a.writeState(st); err != nil {
		a.inboundUnconfirmed = true
		return err
	}
	a.multiBlocked = st.MultiBlocked
	clear(a.multiPeers)
	clear(a.multiPending)
	clear(a.multiPendingRevoke)
	a.retiredConfigDigest = st.RetiredConfigDigest
	a.cfg.Inbound.PrivateKey = ""
	a.started = false
	return nil
}

// Called under restartMu. The state file is authoritative across restarts.
// Publish peer changes in memory only after their rename and directory sync.
func (a *Adapter) reconcileRetiredPeer(id string, checkOnly bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !peerInterfaceAbsent(a.cfg.Inbound.withDefaults().Interface) {
		return errRetiredState
	}
	state, err := readRetiredFile(a.statePath())
	if err != nil {
		return err
	}
	config, err := readRetiredFile(a.cfg.ConfigPath)
	if err != nil {
		return err
	}
	if state == nil {
		if config != nil || len(a.allPeersLocked()) > 0 || a.pendingRetiredPeer != "" {
			return errRetiredState
		}
		return a.denyUnconfiguredLocked(id, checkOnly)
	}
	var saved savedState
	if json.Unmarshal(state, &saved) != nil || saved.Inbound.PrivateKey != "" || saved.Inbound.Interface != a.cfg.Inbound.Interface || saved.RetiredConfigDigest != a.retiredConfigDigest {
		return errRetiredState
	}
	if config != nil {
		if checkOnly || configDigest(config) != saved.RetiredConfigDigest {
			return errRetiredState
		}
	}
	savedPeers := savedPeerMap(saved)
	// A failed write can land its rename before fsync returns an error.
	// Only the exact in-flight deletion can explain a different disk roster.
	if !maps.Equal(savedPeers, a.allPeersLocked()) {
		expected := a.allPeersLocked()
		switch {
		case a.pendingRetiredPeer != "":
			delete(expected, a.pendingRetiredPeer)
		case id == "" && saved.InboundID == "" && len(saved.PeerRetirements) == 0 && len(a.peerRetirements) != 0:
			// Retry a whole-binding retirement whose rename landed before
			// directory fsync failed.
			for owner := range a.peerRetirements {
				delete(expected, owner)
			}
		default:
			return errRetiredState
		}
		if !maps.Equal(expected, savedPeers) {
			return errRetiredState
		}
	}
	peer, had := saved.Peers[id]
	_, debt := saved.PeerRetirements[id]
	if checkOnly && debt || had && (checkOnly || sharedPeerKey(savedPeers, id, peer.PublicKey)) {
		return errRetiredState
	}
	if config != nil {
		if err := os.Remove(a.cfg.ConfigPath); err != nil {
			return errRetiredState
		}
	}
	// Complete any earlier failed directory sync before accepting the disk
	// roster or committing a second user's change.
	dir, err := os.Open(filepath.Dir(a.cfg.ConfigPath))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return err
	}
	if a.pendingRetiredPeer != "" {
		a.peers = maps.Clone(saved.Peers)
		a.multiPeers = cloneMultiPeers(saved.MultiPeers)
		a.peerRetirements = maps.Clone(saved.PeerRetirements)
		if a.peerRetirements == nil {
			a.peerRetirements = make(map[string]peerRetirement)
		}
		a.pendingRetiredPeer = ""
	}
	if id == "" && (saved.InboundID != "" || len(saved.PeerRetirements) != 0 || len(a.peerRetirements) != 0) {
		saved.InboundID = ""
		// The link and its launch file are both gone. Unconfirmed desired
		// grants must not carry over to a different binding on this slot.
		for owner := range saved.PeerRetirements {
			delete(saved.Peers, owner)
		}
		saved.PeerRetirements = nil
		if err := a.writeState(saved); err != nil {
			return err
		}
		a.peers = maps.Clone(saved.Peers)
		clear(a.peerRetirements)
	}
	if id == "" {
		a.inboundID = ""
	}
	if had || debt {
		delete(saved.Peers, id)
		delete(saved.PeerRetirements, id)
		a.pendingRetiredPeer = id
		if err := a.writeState(saved); err != nil {
			return err
		}
		delete(a.peers, id)
		delete(a.peerRetirements, id)
		a.pendingRetiredPeer = ""
	}
	return a.denyUnconfiguredLocked(id, checkOnly)
}

// A withdrawal can precede the first inbound. The inactive generation must
// remember it too, before a delayed device snapshot or binding can arrive.
func (a *Adapter) denyUnconfiguredLocked(id string, checkOnly bool) error {
	if !a.cfg.MultiDevice || id == "" || (a.multiBlocked[id] && !a.removalPending[id]) {
		return nil
	}
	if checkOnly {
		return errRetiredState
	}
	st := a.stateLocked()
	st.MultiBlocked[id] = true
	delete(st.RemovalPending, id)
	delete(st.RemovalOnly, id)
	if err := a.writeState(st); err != nil {
		return err
	}
	a.multiBlocked[id] = true
	delete(a.removalPending, id)
	delete(a.removalOnly, id)
	return nil
}

func savedPeerMap(st savedState) map[string]Peer {
	peers := make(map[string]Peer, len(st.Peers)+len(st.MultiPeers))
	for userID, peer := range st.Peers {
		peers[userID] = peer
	}
	for userID, devices := range st.MultiPeers {
		for deviceID, peer := range devices {
			peers[userID+"\x00"+deviceID] = peer
		}
	}
	return peers
}

func readRetiredFile(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return nil, errRetiredState
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errRetiredState
	}
	return b, nil
}
