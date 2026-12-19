package cascades

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREGenerationReader is backed by the registered PANELв†’NODE mTLS transport.
// Generation values from the persisted attempt are never accepted as proof.
type GREGenerationReader interface {
	ReadGREGeneration(context.Context, uuid.UUID) (wire.GREGeneration, error)
}

// ActiveGREDrawingProof returns proof for exactly the GRE links carried by one
// rendered chain. It reads every endpoint generation over mTLS first, then
// takes the time boundary used for the database/lease checks.
func (s *DBStore) ActiveGREDrawingProof(ctx context.Context, node uuid.UUID, linkIDs []uuid.UUID, generations GREGenerationReader, now func() time.Time) (wire.GREDrawingProof, error) {
	if node == uuid.Nil || len(linkIDs) == 0 || generations == nil {
		return wire.GREDrawingProof{}, ErrInvalidWrite
	}
	seen := make(map[uuid.UUID]bool, len(linkIDs))
	allocations := make([]GREAllocation, 0, len(linkIDs))
	for _, linkID := range linkIDs {
		if linkID == uuid.Nil || seen[linkID] {
			return wire.GREDrawingProof{}, ErrInvalidWrite
		}
		seen[linkID] = true
		row, err := s.queries.FindGREAllocation(ctx, linkID)
		if cascadeNoRows(err) {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		if err != nil {
			return wire.GREDrawingProof{}, fmt.Errorf("read GRE drawing allocation: %w", err)
		}
		allocation := greAllocation(row)
		if allocation.From != node && allocation.To != node {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		allocations = append(allocations, allocation)
	}
	if len(allocations) == 0 {
		return wire.GREDrawingProof{}, ErrGREMaterialChanged
	}
	cascade := allocations[0].CascadeID
	for _, allocation := range allocations[1:] {
		if allocation.CascadeID != cascade {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
	}
	parts, err := s.Parts(ctx, []uuid.UUID{cascade})
	if err != nil {
		return wire.GREDrawingProof{}, fmt.Errorf("read GRE drawing topology: %w", err)
	}
	protocols := make(map[uuid.UUID]string, len(allocations))
	for _, allocation := range allocations {
		protocol := currentGRELinkProtocol(parts[cascade], allocation)
		if protocol == "" {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		protocols[allocation.LinkID] = protocol
	}

	nodeIDs := make([]uuid.UUID, 0, len(allocations)+1)
	addNode := func(id uuid.UUID) {
		if !slices.Contains(nodeIDs, id) {
			nodeIDs = append(nodeIDs, id)
		}
	}
	addNode(node)
	for _, allocation := range allocations {
		addNode(allocation.From)
		addNode(allocation.To)
	}
	observed := make(map[uuid.UUID]uuid.UUID, len(nodeIDs))
	for _, id := range nodeIDs {
		generation, err := generations.ReadGREGeneration(ctx, id)
		if err != nil {
			return wire.GREDrawingProof{}, fmt.Errorf("read GRE drawing generation: %w", err)
		}
		if generation.NodeID != id || generation.Generation == uuid.Nil {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		observed[id] = generation.Generation
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	at := now().UTC()
	if at.IsZero() {
		return wire.GREDrawingProof{}, ErrInvalidWrite
	}
	terminal := true
	for _, allocation := range allocations {
		if allocation.From == node {
			terminal = false
			break
		}
	}
	proof := wire.GREDrawingProof{Links: make([]wire.GREDrawingLinkProof, 0, len(allocations))}
	for _, allocation := range allocations {
		raw, err := s.queries.ReadGREAttempt(ctx, allocation.LinkID)
		if cascadeNoRows(err) {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		if err != nil {
			return wire.GREDrawingProof{}, fmt.Errorf("read GRE drawing lease: %w", err)
		}
		var attempt greAttemptState
		if err := json.Unmarshal(raw, &attempt); err != nil {
			return wire.GREDrawingProof{}, fmt.Errorf("decode GRE drawing lease: %w", err)
		}
		if attempt.linkProtocol() != protocols[allocation.LinkID] {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		observedPair := GREGenerations{From: observed[allocation.From], To: observed[allocation.To]}
		_, expires, err := activeGREEndpoint(allocation, attempt, node, observedPair, at)
		if err != nil {
			return wire.GREDrawingProof{}, err
		}
		side := 0
		if node == allocation.To {
			side = 1
		}
		peer := attempt.Acks[1-side]
		if peer == nil || peer.Phase != wire.GREActivated || peer.ExpiresAt == nil {
			return wire.GREDrawingProof{}, ErrGREMaterialChanged
		}
		proof.Links = append(proof.Links, wire.GREDrawingLinkProof{Target: attempt.identity(side), Peer: *peer, Terminal: terminal})
		if proof.ValidUntil.IsZero() || expires.Before(proof.ValidUntil) {
			proof.ValidUntil = expires
		}
	}
	slices.SortFunc(proof.Links, func(a, b wire.GREDrawingLinkProof) int {
		return bytes.Compare(a.Target.LinkID[:], b.Target.LinkID[:])
	})
	if !at.Before(proof.ValidUntil) {
		return wire.GREDrawingProof{}, ErrGREMaterialChanged
	}
	return proof, nil
}

// Resolve the desired protocol from the durable topology, never from an agent.
func desiredGRELinkProtocol(ctx context.Context, db sqlcgen.DBTX, allocation GREAllocation) (string, error) {
	parts, err := NewDBStore(db).Parts(ctx, []uuid.UUID{allocation.CascadeID})
	if err != nil {
		return "", fmt.Errorf("read GRE link protocol: %w", err)
	}
	protocol := currentGRELinkProtocol(parts[allocation.CascadeID], allocation)
	if protocol == "" {
		return "", ErrGREMaterialChanged
	}
	return protocol, nil
}

func currentGRELinkProtocol(parts Parts, allocation GREAllocation) string {
	for _, link := range parts.Links {
		if link.FromNodeID != allocation.From || link.ToNodeID != allocation.To {
			continue
		}
		if leg, err := planStoredGRELeg(parts, legKey{pair: nodePair{allocation.From, allocation.To}, tag: int(link.DirectionTag)}); err == nil && int32(leg.greMTU) == allocation.MTU {
			return leg.cell
		}
	}
	return ""
}
