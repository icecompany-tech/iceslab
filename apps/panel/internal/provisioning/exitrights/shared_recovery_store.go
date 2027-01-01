package exitrights

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

// SharedPreview identifies a proposed change, not an authorization. The
// caller is trusted to obtain operator approval for the reviewed moves.
type SharedPreview struct {
	PoolID   string
	FailedID string
	LostID   string
	Digest   string
	Revision int64
	Moves    []SharedMove
}

func (p *sharedTransaction) preview(failedID string, requests []Request) (SharedPreview, error) {
	return p.previewWithLoss(failedID, "", requests)
}

func (p *sharedTransaction) previewWithLoss(failedID, lostID string, requests []Request) (SharedPreview, error) {
	// A dedicated claim is temporary and independent of the measured health.
	// The legacy path has neither inventory evidence nor a claim lock.
	if source, ok := sharedCandidateByID(p.state.Candidates, failedID); ok && source.DedicatedConflict && lostID != failedID {
		return SharedPreview{}, ErrConflict
	}
	if err := p.checkRights(requests); err != nil {
		return SharedPreview{}, err
	}
	allocator := p.allocator
	if lostID != "" {
		var err error
		allocator, err = cloneRecoveryAllocator(p.allocator, lostID)
		if err != nil {
			return SharedPreview{}, err
		}
	}
	plan, err := allocator.PreviewSharedRecovery(failedID, requests)
	if err != nil {
		return SharedPreview{}, err
	}
	result := SharedPreview{PoolID: p.pool, FailedID: failedID, LostID: lostID, Revision: p.state.Revision, Moves: plan.Moves()}
	lost, _ := sharedCandidateByID(p.state.Candidates, lostID)
	encoded, err := json.Marshal(struct {
		Plan              SharedPreview
		Grants            []string
		DedicatedConflict bool `json:",omitempty"`
	}{result, plan.grants, lost.DedicatedConflict})
	if err != nil {
		return SharedPreview{}, fmt.Errorf("encode shared preview: %w", err)
	}
	sum := sha256.Sum256(encoded)
	result.Digest = hex.EncodeToString(sum[:])
	return result, nil
}

// cloneRecoveryAllocator keeps the complete durable occupancy snapshot. Only
// assignments on failedID are re-authorized by PreviewSharedRecovery; slots
// already occupying healthy candidates are capacity inputs, not new grants.
func cloneRecoveryAllocator(source *Allocator, lostID string) (*Allocator, error) {
	source.mu.Lock()
	defer source.mu.Unlock()
	candidate, ok := source.candidates[lostID]
	if !ok || candidate.Scope != ScopeShared {
		return nil, ErrConflict
	}
	clone := &Allocator{
		candidates:   maps.Clone(source.candidates),
		assignments:  maps.Clone(source.assignments),
		loads:        maps.Clone(source.loads),
		revision:     source.revision,
		nextRecovery: source.nextRecovery,
	}
	candidate.Healthy = false
	clone.candidates[lostID] = candidate
	return clone, nil
}

func (s *Store) PreviewRecovery(ctx context.Context, pool, failedID string, requests []Request) (SharedPreview, error) {
	var result SharedPreview
	_, err := s.withSharedPool(ctx, pool, false, func(p *sharedTransaction) error {
		preview, err := p.preview(failedID, requests)
		result = preview
		return err
	})
	if err != nil {
		return SharedPreview{}, err
	}
	return result, nil
}

// PreviewRecoveryWithInventory treats one currently healthy shared candidate
// as lost only in the detached preview model. The inventory must be a fresh,
// ready snapshot from the node-side store; no address or health value is
// accepted from an operator request.
func (s *Store) PreviewRecoveryWithInventory(ctx context.Context, pool, failedID string, inventory addressinventory.Inventory, now time.Time, requests []Request) (SharedPreview, error) {
	var result SharedPreview
	_, err := s.withSharedPool(ctx, pool, false, func(p *sharedTransaction) error {
		lostID, err := sharedLostCandidate(p.state.Candidates, failedID, inventory, now)
		if err != nil {
			return err
		}
		result, err = p.previewWithLoss(failedID, lostID, requests)
		return err
	})
	if err != nil {
		return SharedPreview{}, err
	}
	return result, nil
}

// These pilot ceilings apply even if the caller asks for a faster replay.
// One pool lock and PostgreSQL's clock enforce them across worker restarts.
const (
	maxSharedBatch    = 25
	minSharedInterval = time.Second
)

// CommitRecoveryBatch commits at most one batch. A successful commit
// invalidates the old preview even across restarts. Stopping between calls
// leaves the committed prefix intact without holding a database lock.
func (s *Store) CommitRecoveryBatch(ctx context.Context, preview SharedPreview, requests []Request, batchSize int, interval time.Duration) (SharedState, error) {
	return s.commitRecoveryBatch(ctx, preview, nil, time.Time{}, requests, batchSize, interval, nil)
}

// CommitRecoveryBatchWithInventory repeats the trusted inventory check before
// committing a loss-aware preview. The hook runs in the same transaction after
// slots, candidate health and pool revision have been updated.
func (s *Store) CommitRecoveryBatchWithInventory(ctx context.Context, preview SharedPreview, inventory addressinventory.Inventory, now time.Time, requests []Request, batchSize int, interval time.Duration, hook SharedRecoveryCommitHook) (SharedState, error) {
	return s.commitRecoveryBatch(ctx, preview, &inventory, now, requests, batchSize, interval, hook)
}

func (s *Store) commitRecoveryBatch(ctx context.Context, preview SharedPreview, inventory *addressinventory.Inventory, now time.Time, requests []Request, batchSize int, interval time.Duration, hook SharedRecoveryCommitHook) (SharedState, error) {
	if batchSize <= 0 || batchSize > maxSharedBatch || interval < minSharedInterval || interval%time.Microsecond != 0 {
		return SharedState{}, ErrInvalidRequest
	}
	return s.withSharedPool(ctx, preview.PoolID, false, func(p *sharedTransaction) error {
		if preview.Revision != p.state.Revision {
			return ErrConflict
		}
		now, err := p.q.SharedClock(ctx)
		if err != nil {
			return fmt.Errorf("read shared clock: %w", err)
		}
		if now.Before(p.state.NextBatchAt) {
			return ErrConflict
		}
		lostID := ""
		if preview.LostID != "" {
			if inventory == nil || now.IsZero() {
				return ErrConflict
			}
			var lossErr error
			lostID, lossErr = sharedLostCandidate(p.state.Candidates, preview.FailedID, *inventory, now)
			if lossErr != nil || lostID != preview.LostID {
				return ErrConflict
			}
			observed, err := time.Parse(time.RFC3339Nano, inventory.ObservedAt)
			if err != nil {
				return ErrConflict
			}
			p.inventoryDeadline = observed.Add(addressinventory.MaxAge)
			// The provider may release the claim without changing this pool's
			// revision. Hold the evidence through the final inventory check.
			if lost, _ := sharedCandidateByID(p.state.Candidates, lostID); lost.DedicatedConflict {
				claims, err := p.q.LockDedicatedSharedConflict(ctx, lost.PublicIP)
				if err != nil {
					return fmt.Errorf("lock dedicated address claim: %w", err)
				}
				if len(claims) == 0 {
					return ErrConflict
				}
			}
		}
		current, err := p.previewWithLoss(preview.FailedID, lostID, requests)
		if err != nil {
			return err
		}
		if (len(current.Moves) == 0 && current.LostID == "") || current.Digest != preview.Digest || !slices.Equal(current.Moves, preview.Moves) || current.LostID != preview.LostID {
			return ErrConflict
		}
		before := p.state
		rows := make([]Assignment, min(batchSize, len(current.Moves)))
		for i := range rows {
			rows[i] = current.Moves[i].After
		}
		if err := p.putRows(ctx, rows); err != nil {
			return err
		}
		if lostID != "" {
			candidate, ok := sharedCandidateByID(p.state.Candidates, lostID)
			if !ok {
				return ErrConflict
			}
			updated, err := p.q.MarkSharedCandidateUnhealthy(ctx, sqlcgen.MarkSharedCandidateUnhealthyParams{PoolID: p.pool, CandidateID: candidate.ID, PublicIp: candidate.PublicIP})
			if err != nil {
				return fmt.Errorf("mark lost shared candidate unhealthy: %w", err)
			}
			if updated != 1 {
				return ErrConflict
			}
		}
		if err := p.advance(ctx, interval); err != nil {
			return err
		}
		if hook != nil {
			tx, err := sharedRecoveryTx(p)
			if err != nil {
				return err
			}
			if err := hook(ctx, tx, before, p.state, slices.Clone(current.Moves[:len(rows)])); err != nil {
				return fmt.Errorf("shared recovery commit hook: %w", err)
			}
		}
		return nil
	})
}

func sharedCandidateByID(candidates []Candidate, id string) (Candidate, bool) {
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate, true
		}
	}
	return Candidate{}, false
}

func sharedLostCandidate(candidates []Candidate, failedID string, inventory addressinventory.Inventory, now time.Time) (string, error) {
	candidate, ok := sharedCandidateByID(candidates, failedID)
	if !ok || candidate.Scope != ScopeShared {
		return "", ErrConflict
	}
	if inventory.Status != "ready" || inventory.NodeID != candidate.NodeID || now.IsZero() {
		return "", ErrUnconfirmed
	}
	observed, err := time.Parse(time.RFC3339Nano, inventory.ObservedAt)
	if err != nil || observed.After(now) || now.Sub(observed) >= addressinventory.MaxAge {
		return "", ErrUnconfirmed
	}
	found := false
	for _, address := range inventory.Addresses {
		if address.ID != candidate.ID {
			continue
		}
		if found {
			return "", ErrConflict
		}
		found = true
		// A live interface alone cannot prove a loss. Only an independent
		// store claim on this exact confirmed host can block its shared use.
		if address.Up && (!candidate.DedicatedConflict || candidate.Healthy || !candidate.Confirmed ||
			candidate.State != AddressConfirmed || address.Kind != "host" || address.State != "confirmed" ||
			candidate.PublicIP == "" || address.PublicIP != candidate.PublicIP) {
			return "", ErrConflict
		}
	}
	return candidate.ID, nil
}
