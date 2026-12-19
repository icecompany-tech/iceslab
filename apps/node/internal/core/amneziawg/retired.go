package amneziawg

import (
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
		expected, err := renderConfig(st.Inbound, sortedPeers(st.Peers))
		if err != nil {
			return errRetiredState
		}
		st.RetiredConfigDigest = configDigest([]byte(expected))
	}
	if config != nil && configDigest(config) != st.RetiredConfigDigest {
		return errRetiredState
	}
	if st.Inbound.PrivateKey == "" {
		// An earlier attempt already committed the inactive state.
		return nil
	}
	st.Inbound.PrivateKey = ""
	if err := a.writeState(st); err != nil {
		a.inboundUnconfirmed = true
		return err
	}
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
		if config != nil || len(a.peers) > 0 || a.pendingRetiredPeer != "" {
			return errRetiredState
		}
		return nil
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
	// A failed write can land its rename before fsync returns an error.
	// Only the exact in-flight deletion can explain a different disk roster.
	if !maps.Equal(saved.Peers, a.peers) {
		if a.pendingRetiredPeer == "" {
			return errRetiredState
		}
		expected := maps.Clone(a.peers)
		delete(expected, a.pendingRetiredPeer)
		if !maps.Equal(expected, saved.Peers) {
			return errRetiredState
		}
	}
	peer, had := saved.Peers[id]
	if had && (checkOnly || sharedPeerKey(saved.Peers, id, peer.PublicKey)) {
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
		a.pendingRetiredPeer = ""
	}
	if id == "" && saved.InboundID != "" {
		saved.InboundID = ""
		if err := a.writeState(saved); err != nil {
			return err
		}
	}
	if id == "" {
		a.inboundID = ""
	}
	if had {
		delete(saved.Peers, id)
		a.pendingRetiredPeer = id
		if err := a.writeState(saved); err != nil {
			return err
		}
		delete(a.peers, id)
		a.pendingRetiredPeer = ""
	}
	return nil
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
