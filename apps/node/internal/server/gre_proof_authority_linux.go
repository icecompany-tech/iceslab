package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

type greProofKey struct {
	target wire.GREIdentity
	phase  wire.GREPhase
}

type greProofAuthority struct {
	boot    wire.GREGeneration
	clock   func() time.Time
	mu      sync.Mutex
	intents map[uuid.UUID]wire.GREIntentProof
	staged  map[uuid.UUID]wire.GREIntentProof
	peers   map[greProofKey]wire.GREPeerProof
	drawing *wire.GREDrawingProof
}

// NewGREProofAuthority receives evidence only from the agent's existing mTLS
// control channel. It requires no outbound client or extra credentials.
func NewGREProofAuthority() GREApplyAuthority {
	return &greProofAuthority{clock: time.Now, intents: make(map[uuid.UUID]wire.GREIntentProof), staged: make(map[uuid.UUID]wire.GREIntentProof),
		peers: make(map[greProofKey]wire.GREPeerProof)}
}

func (a *greProofAuthority) attach(boot wire.GREGeneration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.boot.Generation != uuid.Nil || boot.NodeID == uuid.Nil || boot.Generation == uuid.Nil {
		return chain.ErrGREConflict
	}
	a.boot = boot
	return nil
}

func (a *greProofAuthority) handleProof(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, 128<<10)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil || !validGREJSON(json.NewDecoder(bytes.NewReader(raw)), 0, false) {
		writeError(w, http.StatusBadRequest, "GRE_INVALID", "invalid GRE proof bundle")
		return
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var bundle wire.GREProofBundle
	if d.Decode(&bundle) != nil || d.Decode(new(json.RawMessage)) != io.EOF || !validGREProofIntentJSON(raw) {
		writeError(w, http.StatusBadRequest, "GRE_INVALID", "invalid GRE proof bundle")
		return
	}
	if a.receive(bundle) != nil {
		writeError(w, http.StatusConflict, "GRE_UNVERIFIED", "GRE proof bundle refused")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validGREProofIntentJSON(raw []byte) bool {
	var envelope struct {
		Intents []struct{ Intent json.RawMessage }
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false
	}
	for _, proof := range envelope.Intents {
		if _, _, _, err := decodeGREIntent(bytes.NewReader(proof.Intent)); err != nil {
			return false
		}
	}
	return true
}

func greRevision(raw string) uint64 {
	n, err := strconv.ParseUint(raw, 10, 63)
	if err != nil || strconv.FormatUint(n, 10) != raw {
		return 0
	}
	return n
}

func (a *greProofAuthority) validTarget(id wire.GREIdentity) bool {
	return id.NodeID == a.boot.NodeID && id.Generation == a.boot.Generation && id.AttemptID != uuid.Nil && id.LinkID != uuid.Nil &&
		id.PeerNodeID != uuid.Nil && id.PeerNodeID != id.NodeID && id.PeerGeneration != uuid.Nil && id.PeerGeneration != id.Generation && greRevision(id.Revision) != 0
}

func greOtherEnd(id wire.GREIdentity) wire.GREIdentity {
	id.NodeID, id.PeerNodeID = id.PeerNodeID, id.NodeID
	id.Generation, id.PeerGeneration = id.PeerGeneration, id.Generation
	return id
}

func (a *greProofAuthority) receive(b wire.GREProofBundle) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if b.NodeID != a.boot.NodeID || b.Generation != a.boot.Generation || b.NodeID == uuid.Nil || b.Generation == uuid.Nil ||
		len(b.Intents)+len(b.Peers) == 0 && b.Drawing == nil {
		return chain.ErrGREUnverified
	}
	now := a.clock()
	intents, staged, peers := maps.Clone(a.intents), maps.Clone(a.staged), maps.Clone(a.peers)
	seen := make(map[uuid.UUID]bool, len(b.Intents))
	for _, proof := range b.Intents {
		intent := proof.Intent
		intent.ValidUntil = intent.ValidUntil.UTC()
		proof.Intent = intent
		old := intents[intent.LinkID]
		if seen[intent.LinkID] || !a.validTarget(intent.GREIdentity) || !now.Before(intent.ValidUntil) ||
			intent.ValidUntil.After(now.Add(wire.GREProofLifetime)) || intent.Material.LinkID != intent.LinkID.String() || intent.Material.Revision != intent.Revision {
			return chain.ErrGREUnverified
		}
		if _, _, err := greMaterial(intent.LinkID, intent.Material); err != nil {
			return err
		}
		seen[intent.LinkID] = true
		candidate := staged[intent.LinkID]
		if intent.Predecessor != nil {
			if sameGREIntent(intent, old.Intent) && proof.Withdraws == old.Withdraws {
				continue
			}
			if !matchesGREPredecessor(intent, old.Intent, now) || proof.Withdraws != "" {
				return chain.ErrGREUnverified
			}
			if candidate.Intent.AttemptID != uuid.Nil {
				if sameGREIntent(intent, candidate.Intent) && proof.Withdraws == candidate.Withdraws {
					continue
				}
				if now.Before(candidate.Intent.ValidUntil) || greRevision(intent.Revision) <= greRevision(candidate.Intent.Revision) {
					return chain.ErrGREStale
				}
				deleteGREPeerProofs(peers, candidate.Intent.GREIdentity)
			}
			staged[intent.LinkID] = proof
			continue
		}
		if candidate.Intent.AttemptID != uuid.Nil && intent.GREIdentity != old.Intent.GREIdentity {
			if greRevision(intent.Revision) <= greRevision(candidate.Intent.Revision) ||
				(!intent.RemoveOnly && now.Before(candidate.Intent.ValidUntil)) ||
				(intent.RemoveOnly && greRevision(proof.Withdraws) < greRevision(candidate.Intent.Revision)) {
				return chain.ErrGREStale
			}
			deleteGREPeerProofs(peers, candidate.Intent.GREIdentity)
			delete(staged, intent.LinkID)
		}
		if err := validateGREIntentUpdate(proof, old); err != nil {
			return err
		}
		if old.Intent.GREIdentity != intent.GREIdentity {
			deleteGREPeerProofs(peers, old.Intent.GREIdentity)
		}
		if old.Intent.GREIdentity != intent.GREIdentity || intent.ValidUntil.After(old.Intent.ValidUntil) {
			intents[intent.LinkID] = proof
		}
	}
	if len(intents) > 4095 {
		return chain.ErrGREConflict
	}
	seenPeers := make(map[greProofKey]bool, len(b.Peers))
	for _, peer := range b.Peers {
		intent := intentForGREIdentity(intents, staged, peer.Target)
		key := greProofKey{peer.Target, peer.ACK.Phase}
		if seenPeers[key] || (peer.ACK.Phase != wire.GREPrepared && peer.ACK.Phase != wire.GREProbed) ||
			!validGREPeerACK(peer.Target, peer.ACK, intent, now) || !mirroredGREMaterial(intent.Material, peer.Material) {
			return chain.ErrGREUnverified
		}
		if old, exists := peers[key]; exists && !old.ACK.ExpiresAt.Equal(*peer.ACK.ExpiresAt) {
			return chain.ErrGREStale
		}
		seenPeers[key] = true
		peers[key] = peer
	}
	if b.Drawing != nil {
		if !validGREProofDrawing(*b.Drawing, intents, now) || !newGREDrawingAllowed(a.drawing, *b.Drawing) {
			return chain.ErrGREUnverified
		}
		a.drawing = b.Drawing
	}
	a.intents, a.staged, a.peers = intents, staged, peers
	return nil
}

func validateGREIntentUpdate(next, old wire.GREIntentProof) error {
	intent := next.Intent
	rev, previous, withdraws := greRevision(intent.Revision), greRevision(old.Intent.Revision), greRevision(next.Withdraws)
	if rev < previous || (next.Withdraws != "" && withdraws == 0) || intent.RemoveOnly != (withdraws > 0) ||
		intent.RemoveOnly && withdraws >= rev ||
		old.Intent.RemoveOnly && !intent.RemoveOnly && old.Intent.AttemptID == intent.AttemptID {
		return chain.ErrGREStale
	}
	if rev == previous {
		compared := old
		if intent.RemoveOnly {
			compared.Intent.ValidUntil = intent.ValidUntil
		}
		if compared.Withdraws != next.Withdraws || !sameGREIntent(compared.Intent, next.Intent) {
			return chain.ErrGREStale
		}
	}
	return nil
}

func validGREPeerACK(target wire.GREIdentity, ack wire.GREACK, intent wire.GREAdmittedIntent, now time.Time) bool {
	return target.LinkID != uuid.Nil && target == intent.GREIdentity && !intent.RemoveOnly && ack.GREIdentity == greOtherEnd(target) &&
		ack.ExpiresAt != nil && now.Before(*ack.ExpiresAt) && !ack.ExpiresAt.After(intent.ValidUntil)
}

func mirroredGREMaterial(local, peer wire.ChainGRETunnel) bool {
	id, err := uuid.Parse(peer.LinkID)
	if err != nil || peer.LinkID != local.LinkID || peer.Revision != local.Revision || peer.Iface != local.Iface {
		return false
	}
	left, _, err := greMaterial(id, local)
	if err != nil {
		return false
	}
	right, _, err := greMaterial(id, peer)
	return err == nil && left.InnerLocal == right.InnerPeer && left.InnerPeer == right.InnerLocal &&
		left.OuterLocal == right.OuterPeer && left.OuterPeer == right.OuterLocal && left.MTU == right.MTU
}

func validGREProofDrawing(d wire.GREDrawingProof, intents map[uuid.UUID]wire.GREIntentProof, now time.Time) bool {
	digest, err := hex.DecodeString(d.SHA256)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != d.SHA256 || len(d.Links) == 0 || !now.Before(d.ValidUntil) {
		return false
	}
	seen := make(map[uuid.UUID]bool, len(d.Links))
	for _, end := range d.Links {
		id := end.Target.LinkID
		if seen[id] || end.Peer.Phase != wire.GREActivated || !validGREPeerACK(end.Target, end.Peer, intents[id].Intent, now) || d.ValidUntil.After(*end.Peer.ExpiresAt) {
			return false
		}
		seen[id] = true
	}
	return true
}

func newGREDrawingAllowed(old *wire.GREDrawingProof, next wire.GREDrawingProof) bool {
	if old == nil {
		return true
	}
	previous := make(map[uuid.UUID]wire.GREDrawingLinkProof, len(old.Links))
	for _, end := range old.Links {
		previous[end.Target.LinkID] = end
	}
	higher := false
	for _, end := range next.Links {
		before, exists := previous[end.Target.LinkID]
		if !exists || greRevision(end.Target.Revision) > greRevision(before.Target.Revision) {
			higher = true
			continue
		}
		if end.Target != before.Target || end.Peer.GREIdentity != before.Peer.GREIdentity || end.Terminal != before.Terminal ||
			!end.Peer.ExpiresAt.Equal(*before.Peer.ExpiresAt) {
			return false
		}
	}
	return higher || next.SHA256 == old.SHA256 && len(next.Links) == len(old.Links) && !next.ValidUntil.After(old.ValidUntil)
}

func (a *greProofAuthority) Admit(_ context.Context, intent wire.GREAdmittedIntent) (uint64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	proof := a.intents[intent.LinkID]
	if candidate := a.staged[intent.LinkID]; candidate.Intent.GREIdentity == intent.GREIdentity {
		proof = candidate
	}
	intent.ValidUntil = intent.ValidUntil.UTC()
	if !sameGREIntent(intent, proof.Intent) || !a.clock().Before(proof.Intent.ValidUntil) {
		return 0, chain.ErrGREUnverified
	}
	return greRevision(proof.Withdraws), nil
}

func (a *greProofAuthority) PeerProof(_ context.Context, peer wire.GREIdentity, phase wire.GREPhase) (wire.GREACK, wire.ChainGRETunnel, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	target := greOtherEnd(peer)
	e := a.peers[greProofKey{target, phase}]
	if e.ACK.GREIdentity != peer || !validGREPeerACK(e.Target, e.ACK, intentForGREIdentity(a.intents, a.staged, target), a.clock()) {
		return wire.GREACK{}, wire.ChainGRETunnel{}, chain.ErrGREUnverified
	}
	return e.ACK, e.Material, nil
}

func (a *greProofAuthority) AuthorizeDrawing(_ context.Context, digest [sha256.Size]byte) (wire.GREDrawingProof, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.drawing == nil || a.drawing.SHA256 != hex.EncodeToString(digest[:]) || !validGREProofDrawing(*a.drawing, a.intents, a.clock()) {
		return wire.GREDrawingProof{}, chain.ErrGREUnverified
	}
	return *a.drawing, nil
}
