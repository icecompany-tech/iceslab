package parity_test

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

// The pool version and proposed move can stay identical when the authority
// for a recovery changes. The original approval must nevertheless expire.
func checkReleasedRecovery(t *testing.T, f productAccessOperator, store *exitrights.Store, lease exitrights.Lease, request exitrights.Request, revision int64, shared, dedicated uuid.UUID, primary batchRecoveryAddress) {
	t.Helper()
	source := dedicatedNATAddress(shared, "eth0", "10.77.1.41", "4.2.2.3")
	spare := dedicatedNATAddress(shared, "eth1", "10.77.1.42", "4.2.2.4")
	saveBatchRecoveryInventory(t, f, shared, []batchRecoveryAddress{source, spare})
	candidate := func(a batchRecoveryAddress) exitrights.Candidate {
		return exitrights.Candidate{ID: a.ID.String(), PoolID: request.PoolID, NodeID: shared.String(), PublicIP: a.PublicIP, Scope: exitrights.ScopeShared, Weight: 1, Capacity: 5, SoftLimit: 5, Healthy: true, Confirmed: true, State: exitrights.AddressConfirmed}
	}
	pool := request.PoolID
	policy := exitrights.SharedPoolPolicy{PoolID: pool, Defaults: exitrights.SharedLimits{Soft: 5, Hard: 5}}
	old := candidate(source)
	if _, err := store.ConfigureSharedPool(f.ctx, pool, revision, []exitrights.Candidate{old}, nil, policy); err != nil {
		t.Fatal("replace vacant catalog", err)
	}
	slot, state, err := store.AssignSharedState(f.ctx, request)
	if err != nil || slot.CandidateID != old.ID {
		t.Fatal("reserve third user's new source", err)
	}
	saveBatchRecoveryInventory(t, f, dedicated, []batchRecoveryAddress{primary, dedicatedNATAddress(dedicated, "eth2", "10.77.0.43", source.PublicIP)})
	requests := []exitrights.Request{request}
	forged := old
	forged.DedicatedConflict = true
	if _, err := store.ConfigureSharedPool(f.ctx, pool, state.Revision, []exitrights.Candidate{forged}, requests, policy); !errors.Is(err, exitrights.ErrInvalidRequest) {
		t.Fatal("accepted conflict flag from caller")
	}
	before, err := store.ConfigureSharedPool(f.ctx, pool, state.Revision, []exitrights.Candidate{old, candidate(spare)}, requests, policy)
	if err != nil || !slices.Equal(before.Assignments, state.Assignments) {
		t.Fatal("add spare without changing held slots", err)
	}
	read := func() addressinventory.Inventory {
		inv, found, err := addressinventory.New(f.pool).Read(f.ctx, shared, time.Now().UTC())
		if err != nil || !found || inv.Status != "ready" {
			t.Fatal("read recovery inventory", err)
		}
		return inv
	}
	if _, err := store.PreviewRecovery(f.ctx, pool, old.ID, requests); !errors.Is(err, exitrights.ErrConflict) {
		t.Error("dedicated conflict bypassed the inventory requirement")
	}
	inv := read()
	plan, err := store.PreviewRecoveryWithInventory(f.ctx, pool, old.ID, inv, time.Now().UTC(), requests)
	if err != nil || len(plan.Moves) != 1 || plan.Moves[0].Before != slot || plan.Moves[0].After.CandidateID != spare.ID.String() {
		t.Fatal("review occupied live source", err)
	}
	// A slow commit callback may exhaust the TTL even after a valid claim
	// lock. No HTTP-level guard is installed on this direct store.
	edge := inv
	deadline := time.Now().UTC().Add(1200 * time.Millisecond)
	edge.ObservedAt = deadline.Add(-addressinventory.MaxAge).Format(time.RFC3339Nano)
	entered := false
	_, err = store.CommitRecoveryBatchWithInventory(f.ctx, plan, edge, time.Now().UTC(), requests, 1, time.Second,
		func(context.Context, pgx.Tx, exitrights.SharedState, exitrights.SharedState, []exitrights.SharedMove) error {
			entered = true
			time.Sleep(time.Until(deadline.Add(20 * time.Millisecond)))
			return nil
		})
	if !entered || !errors.Is(err, exitrights.ErrConflict) {
		t.Fatal("dedicated recovery outlived its inventory snapshot")
	}
	unchanged, err := store.ReadSharedPool(f.ctx, pool)
	if err != nil || unchanged.Revision != before.Revision || !unchanged.NextBatchAt.Equal(before.NextBatchAt) ||
		!slices.Equal(unchanged.Candidates, before.Candidates) || !slices.Equal(unchanged.Assignments, before.Assignments) {
		t.Fatal("dedicated expired snapshot left a partial commit")
	}
	action := func() exitrights.LeaseAction {
		return exitrights.LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
	}
	lease, err = store.Revoke(f.ctx, action())
	if err != nil {
		t.Fatal("revoke dedicated claim", err)
	}
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		lease, err = store.Cleanup(f.ctx, exitrights.CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side, PublicIP: lease.PublicIP, SessionsClosed: true, ForwardsClosed: true})
		if err != nil {
			t.Fatal("clean dedicated side", err)
		}
	}
	if lease.State != exitrights.LeaseQuarantine || time.Until(lease.QuarantineUntil) > time.Second {
		t.Fatal("unexpected quarantine")
	}
	time.Sleep(time.Until(lease.QuarantineUntil))
	lease, err = store.Release(f.ctx, action())
	if err != nil || lease.State != exitrights.LeaseReleased {
		t.Fatal("release dedicated claim", err)
	}
	reject := func(inv addressinventory.Inventory) {
		t.Helper()
		if _, err := store.CommitRecoveryBatchWithInventory(f.ctx, plan, inv, time.Now().UTC(), requests, 1, time.Second, nil); !errors.Is(err, exitrights.ErrConflict) {
			t.Fatal("accepted approval after release", err)
		}
		after, err := store.ReadSharedPool(f.ctx, pool)
		if err != nil || after.Revision != before.Revision || !after.NextBatchAt.Equal(before.NextBatchAt) || !slices.Equal(before.Assignments, after.Assignments) {
			t.Fatal("stale approval mutated pool", err)
		}
	}
	reject(inv)
	restored, err := store.ReadSharedPool(f.ctx, pool)
	if err != nil || !slices.Contains(restored.Candidates, old) {
		t.Error("dedicated release did not restore the original measured health")
	}
	saveBatchRecoveryInventory(t, f, shared, []batchRecoveryAddress{spare})
	lost := read()
	fresh, err := store.PreviewRecoveryWithInventory(f.ctx, pool, old.ID, lost, time.Now().UTC(), requests)
	if err != nil || !slices.Equal(plan.Moves, fresh.Moves) || fresh.Digest == plan.Digest {
		t.Fatal("lost source reused dedicated-conflict approval", err)
	}
	reject(lost)
}
