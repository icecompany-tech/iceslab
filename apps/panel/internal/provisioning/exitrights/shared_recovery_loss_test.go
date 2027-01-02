package exitrights

import (
	"errors"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

func TestSharedLostCandidateRequiresFreshAbsentOrDownInventory(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	candidate := testCandidate("lost-address", "pool", ScopeShared)
	base := addressinventory.Inventory{
		NodeID:     candidate.NodeID,
		Status:     "ready",
		ObservedAt: now.Add(-time.Second).Format(time.RFC3339Nano),
	}

	tests := []struct {
		name    string
		current Candidate
		inv     addressinventory.Inventory
		want    string
		wantErr error
	}{
		{name: "missing address", current: candidate, inv: base, want: candidate.ID},
		{name: "down address", current: candidate, inv: withRecoveryAddress(base, candidate, false, "wrong-ip", "unverified"), want: candidate.ID},
		{name: "already unhealthy can be previewed again", current: unhealthyCandidate(candidate), inv: base, want: candidate.ID},
		{name: "up unconfirmed mismatching address is not lost", current: candidate, inv: withRecoveryAddress(base, candidate, true, "203.0.113.99", "unverified"), wantErr: ErrConflict},
		{name: "up confirmed matching address is not lost", current: candidate, inv: withRecoveryAddress(base, candidate, true, candidate.PublicIP, "confirmed"), wantErr: ErrConflict},
		{name: "stale inventory", current: candidate, inv: addressinventory.Inventory{NodeID: candidate.NodeID, Status: "ready", ObservedAt: now.Add(-addressinventory.MaxAge - time.Second).Format(time.RFC3339Nano)}, wantErr: ErrUnconfirmed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sharedLostCandidate([]Candidate{tc.current}, tc.current.ID, tc.inv, now)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("sharedLostCandidate() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("sharedLostCandidate() = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestSharedRecoveryPreviewCanRepeatAfterLossWasCommitted(t *testing.T) {
	pool := "recovery-pool"
	failed := testCandidate("recovery-lost", pool, ScopeShared)
	failed.Healthy = false
	target := testCandidate("recovery-target", pool, ScopeShared)
	request := testSharedRequest("recovery-user", pool, "recovery-product")
	assignment := Assignment{
		ID:          stableAssignmentID(request.UserID + "\x00" + pool),
		UserID:      request.UserID,
		PoolID:      pool,
		Product:     request.Product,
		CandidateID: failed.ID,
		NodeID:      failed.NodeID,
		PublicIP:    failed.PublicIP,
		Scope:       ScopeShared,
		Priority:    1,
	}
	candidates := []Candidate{failed, target}
	allocator, err := RestoreAllocator(candidates, []Assignment{assignment}, []Request{request})
	if err != nil {
		t.Fatal(err)
	}
	p := &sharedTransaction{
		pool:      pool,
		state:     SharedState{Revision: 7, Candidates: candidates, Assignments: []Assignment{assignment}},
		allocator: allocator,
		authorize: func(Request) error { return nil },
	}

	preview, err := p.previewWithLoss(failed.ID, failed.ID, []Request{request})
	if err != nil {
		t.Fatal(err)
	}
	if preview.LostID != failed.ID || len(preview.Moves) != 1 || preview.Moves[0].After.CandidateID != target.ID {
		t.Fatalf("repeat loss preview = %+v", preview)
	}
}

func TestSharedRecoveryPreviewCountsOccupiedHealthySlotsWithoutReauthorizingThem(t *testing.T) {
	pool := "occupied-recovery-pool"
	failed := testCandidate("occupied-recovery-lost", pool, ScopeShared)
	failed.Healthy = false
	target := testCandidate("occupied-recovery-target", pool, ScopeShared)
	target.Capacity = 2
	failedAssignment := recoveryAssignment("recovery-lost-user", pool, "recovery-product", failed)
	occupiedAssignment := recoveryAssignment("already-occupied-user", pool, "recovery-product", target)
	requests := []Request{testSharedRequest(failedAssignment.UserID, pool, failedAssignment.Product)}
	allocator, err := NewAllocator([]Candidate{failed, target})
	if err != nil {
		t.Fatal(err)
	}
	allocator.assignments[failedAssignment.UserID+"\x00"+pool] = failedAssignment
	allocator.assignments[occupiedAssignment.UserID+"\x00"+pool] = occupiedAssignment
	allocator.loads[failed.ID] = 1
	allocator.loads[target.ID] = 1
	p := &sharedTransaction{
		pool:      pool,
		state:     SharedState{Revision: 9, Candidates: []Candidate{failed, target}, Assignments: []Assignment{failedAssignment, occupiedAssignment}},
		allocator: allocator,
		authorize: func(Request) error { return nil },
	}

	preview, err := p.previewWithLoss(failed.ID, failed.ID, requests)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Moves) != 1 || preview.Moves[0].Before.UserID != failedAssignment.UserID || preview.Moves[0].After.CandidateID != target.ID {
		t.Fatalf("occupied-target preview = %+v", preview)
	}
}

func unhealthyCandidate(candidate Candidate) Candidate {
	candidate.Healthy = false
	return candidate
}

func withRecoveryAddress(inventory addressinventory.Inventory, candidate Candidate, up bool, publicIP, state string) addressinventory.Inventory {
	inventory.Addresses = []addressinventory.Address{{ID: candidate.ID, Up: up, PublicIP: publicIP, State: state}}
	return inventory
}

func recoveryAssignment(user, pool, product string, candidate Candidate) Assignment {
	return Assignment{
		ID:          stableAssignmentID(user + "\x00" + pool),
		UserID:      user,
		PoolID:      pool,
		Product:     product,
		CandidateID: candidate.ID,
		NodeID:      candidate.NodeID,
		PublicIP:    candidate.PublicIP,
		Scope:       ScopeShared,
		Priority:    1,
	}
}
