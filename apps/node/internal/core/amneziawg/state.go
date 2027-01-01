package amneziawg

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
)

/*
The interface's applied state, kept beside its config so an agent restart
starts from it.

A-114, 22.10: the kernel keeps an awg interface and its peers across an agent
restart, and the new agent knew none of it. Its first ApplyInbound compared the
pushed address against "" (classifyDiff: diffSubnet), took the live interface
down and brought it up with no [Peer] at all. A restart that cost the users
nothing was turned by the agent into all of them disconnected, back one by one
as the panel re-sent /addUser, or never, when the panel could not build the
node's push.

The config file alone cannot be read back into memory: a [Peer] carries a key
and an address, and the adapter needs the user id to remove a peer later. So
the inbound as applied and the peers by user id go here, 0600 like the config
(the server key is in both). A versioned device withdrawal writes the desired
roster and its pending marker before the config or the running interface.

⚠ A node whose agent predates this file has none on its first restart after
the update, and that restart still comes up with no peers, as before.
*/

type savedState struct {
	RetiredLeaseRequests map[string][32]byte          `json:"retiredLeaseRequests,omitempty"`
	DeviceLeaseBinding   string                       `json:"deviceLeaseBinding,omitempty"`
	DeviceJournal        string                       `json:"deviceJournal,omitempty"`
	RetiredConfigDigest  string                       `json:"retiredConfigDigest,omitempty"`
	PendingBinding       string                       `json:"pendingBinding,omitempty"`
	InboundUnconfirmed   bool                         `json:"inboundUnconfirmed,omitempty"`
	Inbound              InboundConfig                `json:"inbound"`
	InboundID            string                       `json:"inboundId,omitempty"`
	Peers                map[string]Peer              `json:"peers"`
	PeerRetirements      map[string]peerRetirement    `json:"peerRetirements,omitempty"`
	MultiPeers           map[string]map[string]Peer   `json:"multiPeers,omitempty"`
	RemovalOnly          map[string]uint64            `json:"removalOnly,omitempty"`
	RemovalPending       map[string]bool              `json:"removalPending,omitempty"`
	MultiBlocked         map[string]bool              `json:"multiBlocked,omitempty"`
	DormantVersions      map[string]map[string]uint64 `json:"dormantVersions,omitempty"`
	MultiVersions        map[string]uint64            `json:"multiVersions,omitempty"`
}

// statePath sits beside the config, under a name awg-quick does not read
// (it reads <iface>.conf only).
func (a *Adapter) statePath() string {
	return peerStatePath(a.cfg.ConfigPath)
}

func peerStatePath(config string) string {
	return strings.TrimSuffix(config, ".conf") + ".state.json"
}

// saveState writes what memory holds now. Called with restartMu held and mu
// free. A revision receipt requires this write to succeed before ACK.
func (a *Adapter) saveState() error {
	a.mu.Lock()
	st := a.stateLocked()
	a.mu.Unlock()
	return a.writeState(st)
}

// A successful file write alone does not confirm a kernel removal.
// Called under restartMu, after applying the peer set. On failure retain
// the pending record so an identical request must perform the sync again.
func (a *Adapter) confirmRemoval(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.stateLocked()
	delete(st.RemovalPending, id)
	delete(st.RemovalOnly, id)
	if err := a.writeState(st); err != nil {
		return err
	}
	delete(a.removalPending, id)
	delete(a.removalOnly, id)
	delete(a.multiPending, id)
	delete(a.multiPendingRevoke, id)
	return nil
}

func (a *Adapter) stateLocked() savedState {
	st := savedState{
		RetiredLeaseRequests: maps.Clone(a.retiredLeaseRequests),
		DeviceJournal:        a.deviceJournal,
		DeviceLeaseBinding:   a.deviceLeaseBinding,
		Inbound:              a.cfg.Inbound,
		InboundID:            a.inboundID,
		PendingBinding:       a.pendingBinding,
		InboundUnconfirmed:   a.inboundUnconfirmed,
		Peers:                make(map[string]Peer, len(a.peers)),
		PeerRetirements:      maps.Clone(a.peerRetirements),
		MultiPeers:           cloneMultiPeers(a.multiPeers),
		MultiBlocked:         maps.Clone(a.multiBlocked),
		RemovalPending:       maps.Clone(a.removalPending),
		RemovalOnly:          maps.Clone(a.removalOnly),
		DormantVersions:      maps.Clone(a.dormantVersions),
		MultiVersions:        make(map[string]uint64, len(a.multiVersions)),
	}
	for id, p := range a.peers {
		st.Peers[id] = p
	}
	for userID, version := range a.multiVersions {
		st.MultiVersions[userID] = version
	}
	if st.Inbound.PrivateKey == "" {
		st.RetiredConfigDigest = a.retiredConfigDigest
	}
	return st
}

func (a *Adapter) writeState(st savedState) error {
	body, err := json.MarshalIndent(st, "", "  ")
	if err == nil {
		write := a.cfg.writeStateFile
		if write == nil {
			write = atomicfile.Write
		}
		err = write(a.statePath(), body, 0o600)
	}
	if err != nil {
		a.logger.Error("amneziawg: could not persist interface state",
			"path", a.statePath(), "err", err)
	}
	return err
}

// loadState restores the state saved by the previous agent, before anything
// else touches the adapter. An inbound saved for another interface is not
// taken. The install-time hooks stay the ones this agent was started with.
// Every peer passes the same check addPeer makes, so a file edited by hand
// cannot put a line into the config that the panel could not.
func (a *Adapter) loadState() {
	body, err := os.ReadFile(a.statePath())
	if err != nil {
		if !os.IsNotExist(err) {
			a.logger.Warn("amneziawg: saved state unreadable, starting without it", "path", a.statePath(), "err", err)
		}
		return
	}
	var st savedState
	if err := json.Unmarshal(body, &st); err != nil {
		a.logger.Warn("amneziawg: saved state unparsable, starting without it", "path", a.statePath(), "err", err)
		return
	}
	if st.Inbound.Interface != a.cfg.Inbound.Interface {
		a.logger.Warn("amneziawg: saved state is for another interface, not taken",
			"saved", st.Inbound.Interface, "interface", a.cfg.Inbound.Interface)
		return
	}
	inbound := st.Inbound
	inbound.PostUp, inbound.PostDown = a.cfg.Inbound.PostUp, a.cfg.Inbound.PostDown
	if inbound.ListenPort == 0 {
		inbound.ListenPort = a.cfg.Inbound.ListenPort
	}
	peers := make(map[string]Peer, len(st.Peers))
	for id, p := range st.Peers {
		if err := validatePeer(p); err != nil {
			a.logger.Warn("amneziawg: saved peer refused", "user", id, "err", err)
			continue
		}
		peers[id] = p
	}
	a.deviceJournal = st.DeviceJournal
	a.deviceLeaseBinding = st.DeviceLeaseBinding
	a.cfg.Inbound = inbound
	a.retiredConfigDigest = st.RetiredConfigDigest
	a.retiredLeaseRequests = st.RetiredLeaseRequests
	a.inboundID = st.InboundID
	a.pendingBinding = st.PendingBinding
	a.inboundUnconfirmed = st.InboundUnconfirmed
	a.peers = peers
	maps.Copy(a.peerRetirements, st.PeerRetirements)
	a.multiPeers = make(map[string]map[string]Peer)
	a.multiVersions = make(map[string]uint64)
	a.dormantVersions = st.DormantVersions
	maps.Copy(a.multiBlocked, st.MultiBlocked)
	maps.Copy(a.removalPending, st.RemovalPending)
	for user, version := range st.RemovalOnly {
		if version > 0 && st.RemovalPending[user] && st.MultiVersions[user] == version {
			a.removalOnly[user] = version
		}
	}
	if a.cfg.MultiDevice {
		// Retain empty multi-device sets as tombstones. RemoveUser deliberately
		// drops the live peers but keeps the version, so a restarted agent must
		// still reject an old replay.
		for userID, version := range st.MultiVersions {
			if userID != "" && strings.IndexByte(userID, 0) < 0 && version != 0 {
				a.multiVersions[userID] = version
			}
		}
		for userID, devices := range st.MultiPeers {
			if a.multiBlocked[userID] || userID == "" || strings.IndexByte(userID, 0) >= 0 || st.MultiVersions[userID] == 0 {
				continue
			}
			valid := make(map[string]Peer, len(devices))
			occupied := a.peersExcludingMultiLocked(userID)
			ok := true
			for deviceID, peer := range devices {
				if deviceID == "" || strings.IndexByte(deviceID, 0) >= 0 {
					ok = false
					break
				}
				canonical, err := allocatedPeer(a.cfg.Inbound, peer.PublicKey, peer.AllowedIP)
				if err != nil {
					ok = false
					break
				}
				// Retain the expected fingerprint even if the local key is
				// unavailable. Startup must fail instead of restoring a bare peer.
				canonical.PSKSHA256 = peer.PSKSHA256
				canonical.device = true
				key := userID + "\x00" + deviceID
				if peerConflict(occupied, key, canonical) != nil {
					ok = false
					break
				}
				occupied[key] = canonical
				valid[deviceID] = canonical
			}
			if ok {
				a.multiPeers[userID] = valid
			}
		}
	}
	a.logger.Info("amneziawg: state of the previous agent restored",
		"interface", inbound.Interface, "peers", len(peers), "configured", inbound.PrivateKey != "")
}

// validatePeer is what renderConfig would refuse about one peer, asked before
// the peer is kept (П-3).
func validatePeer(p Peer) error {
	if err := validateWGKey(p.PublicKey); err != nil {
		return fmt.Errorf("public key: %w", err)
	}
	if err := validateAllowedIP(p.AllowedIP); err != nil {
		return err
	}
	return nil
}
