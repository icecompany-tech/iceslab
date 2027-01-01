package amneziawg

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"slices"
	"time"
)

var errPeerRetirementUnconfirmed = errors.New("WireGuard peer retirement unconfirmed")

// The owner is the state map key. The journal is per interface; BindingID
// prevents a retry from using evidence from a previous binding on that slot.
type peerRetirement struct {
	BindingID string `json:"bindingId"`
	Old       Peer   `json:"old"`
	Prior     []Peer `json:"prior"`
}

func (r peerRetirement) valid(in InboundConfig, binding string) bool {
	canonical, err := allocatedPeer(in, r.Old.PublicKey, r.Old.AllowedIP)
	if err != nil || canonical != r.Old || r.BindingID != binding {
		return false
	}
	oldNet, err := netip.ParsePrefix(r.Old.AllowedIP)
	if err != nil {
		return false
	}
	keys := make(map[string]bool, len(r.Prior))
	found := false
	for _, p := range r.Prior {
		if _, err := base64.StdEncoding.Strict().DecodeString(p.PublicKey); err != nil || validatePeer(p) != nil || keys[p.PublicKey] {
			return false
		}
		keys[p.PublicKey] = true
		if p == r.Old {
			found = true
		} else {
			otherNet, err := netip.ParsePrefix(p.AllowedIP)
			if err != nil || oldNet.Overlaps(otherNet) {
				return false
			}
		}
	}
	return found
}

// Keep the retiring key and /32 unavailable to another owner until readback
// proves that no old grant survives. The same owner may keep its /32.
func (a *Adapter) peerRetirementConflictLocked(owner string, peer Peer) bool {
	if len(a.peerRetirements) == 0 {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(peer.PublicKey)
	if err != nil {
		return true
	}
	canonical := base64.StdEncoding.EncodeToString(key)
	for id, r := range a.peerRetirements {
		if canonical == r.Old.PublicKey {
			return true
		}
		if id != owner {
			oldIP, oldErr := netip.ParsePrefix(r.Old.AllowedIP)
			newIP, newErr := netip.ParsePrefix(peer.AllowedIP)
			if oldErr != nil || newErr != nil || oldIP.Overlaps(newIP) {
				return true
			}
		}
	}
	return false
}

func (a *Adapter) clearPeerRetirements(owners ...string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.stateLocked()
	for _, owner := range owners {
		delete(st.PeerRetirements, owner)
	}
	if err := a.writeState(st); err != nil {
		return err
	}
	for _, owner := range owners {
		delete(a.peerRetirements, owner)
	}
	return nil
}

// Caller holds restartMu and has persisted both the intent and a config
// without the retiring key. An uncertain command is resolved by readback.
func (a *Adapter) finishPeerRetirement(in InboundConfig, owner string, r peerRetirement, expected []Peer) error {
	if !r.valid(in, a.inboundID) || slices.ContainsFunc(expected, r.hasKey) {
		return errPeerRetirementUnconfirmed
	}
	if a.verifyPeerDevice(in, expected, true) == nil {
		return a.clearPeerRetirements(owner)
	}
	remaining := r.remaining()
	if a.verifyPeerDevice(in, remaining, true) != nil {
		if a.verifyPeerDevice(in, r.Prior, true) != nil {
			return errPeerRetirementUnconfirmed
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := a.cfg.command(ctx, a.cfg.AwgBin, "set", in.withDefaults().Interface, "peer", r.Old.PublicKey, "remove")
		cancel()
		// On a lost command ACK, the next readback can prove the exact remainder.
		if err != nil || a.verifyPeerDevice(in, remaining, true) != nil {
			return errPeerRetirementUnconfirmed
		}
	}
	return a.clearPeerRetirements(owner)
}

func (r peerRetirement) remaining() []Peer {
	return slices.DeleteFunc(slices.Clone(r.Prior), func(p Peer) bool { return p == r.Old })
}

// Called under restartMu. Only exact, binding-specific transition tables
// explain a peer roster that differs from the current desired roster.
func (a *Adapter) retirementPeerTables(in InboundConfig) [][]Peer {
	var tables [][]Peer
	for _, r := range a.peerRetirements {
		if r.valid(in, a.inboundID) {
			tables = append(tables, r.Prior, r.remaining())
		}
	}
	return tables
}

func (r peerRetirement) hasKey(p Peer) bool {
	key, err := base64.StdEncoding.DecodeString(p.PublicKey)
	return err != nil || base64.StdEncoding.EncodeToString(key) == r.Old.PublicKey
}

func (a *Adapter) validPeerRetirements(in InboundConfig, peers []Peer) bool {
	for _, r := range a.peerRetirements {
		if !r.valid(in, a.inboundID) || slices.ContainsFunc(peers, r.hasKey) {
			return false
		}
	}
	return true
}

// A restarted agent may find an already-up interface with an older roster.
// Reuse the normal exact readback and never bounce the interface for this debt.
func (a *Adapter) restorePeerRetirements(ctx context.Context, in InboundConfig, peers []Peer) error {
	if len(a.peerRetirements) == 0 {
		return nil
	}
	if a.cfg.AwgBin == "" || a.cfg.AwgQuickBin == "" {
		return errPeerRetirementUnconfirmed
	}
	if a.verifyPeerDevice(in, peers, true) != nil {
		err := a.syncconf(ctx, in.Interface)
		verified := a.verifyPeerDevice(in, peers, true)
		if err != nil || verified != nil {
			var cleanup error
			for owner, r := range a.peerRetirements {
				cleanup = errors.Join(cleanup, a.finishPeerRetirement(in, owner, r, peers))
			}
			return errors.Join(errPeerRetirementUnconfirmed, cleanup)
		}
		a.interfaceChanged()
	}
	owners := make([]string, 0, len(a.peerRetirements))
	for owner := range a.peerRetirements {
		owners = append(owners, owner)
	}
	return a.clearPeerRetirements(owners...)
}
