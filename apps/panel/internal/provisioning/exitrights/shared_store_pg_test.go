package exitrights

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/jackc/pgx/v5/pgxpool"
)

const sharedPoolTestDatabase = "iceslab_shared_pool_test"

func TestSharedPoolStorePostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_SHARED_POOL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_SHARED_POOL_TEST_DATABASE_URL for iceslab_shared_pool_test")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed == nil {
		t.Fatal("ICESLAB_SHARED_POOL_TEST_DATABASE_URL must be a valid URL")
	}
	port, portErr := strconv.Atoi(parsed.Port())
	if portErr != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() != "127.0.0.1" || port < 1 || port > 65535 || parsed.Path != "/"+sharedPoolTestDatabase || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		t.Fatal("ICESLAB_SHARED_POOL_TEST_DATABASE_URL must be a loopback URL with an explicit port and no options")
	}

	ctx := context.Background()
	guard, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	var fresh bool
	err = guard.QueryRow(ctx, `SELECT current_database() = $1
		AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL
		AND to_regnamespace('panel') IS NULL`, sharedPoolTestDatabase).Scan(&fresh)
	guard.Close()
	if err != nil || !fresh {
		t.Fatal("refusing to bootstrap anything except the fresh dedicated loopback database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), nil); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pool.Config().MaxConns < 3 {
		t.Fatalf("shared pool test needs at least three connections, got %d", pool.Config().MaxConns)
	}
	testSharedAuthorizationWindow(t, pool)
	if _, err := NewStore(pool).AssignShared(ctx, sharedPoolRequest("unauthorized-user", "squad-a", "auth-window", "product-shared", "xray")); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("direct store assignment without authority err=%v, want ErrNoAccess", err)
	}
	store := sharedFixtureStore(pool)

	const (
		poolID   = "shared-exit-pool"
		product  = "product-shared"
		protocol = "xray"
	)
	candidates := sharedPoolCandidates(poolID)
	requests := make([]Request, 0, 400)
	for i := 0; i < 400; i++ {
		requests = append(requests, sharedPoolRequest("user-"+strconv.Itoa(i), "squad-a", poolID, product, protocol))
	}
	policy := SharedPoolPolicy{PoolID: poolID, Defaults: SharedLimits{Soft: 50, Hard: 100}}
	configured, err := store.ConfigureSharedPool(ctx, poolID, 0, candidates, requests, policy)
	if err != nil {
		t.Fatal(err)
	}
	if configured.Revision <= 0 || len(configured.Candidates) != 4 || len(configured.Assignments) != 0 {
		t.Fatalf("configured state=%+v", configured)
	}
	baseline, err := store.ReadSharedPool(ctx, poolID)
	if err != nil {
		t.Fatal(err)
	}

	// A wrong expected revision and a policy for another pool must be atomic.
	if _, err := store.ConfigureSharedPool(ctx, poolID, configured.Revision+1, candidates, requests, policy); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong configuration revision err=%v", err)
	}
	wrongPolicy := policy
	wrongPolicy.PoolID = "other-pool"
	if _, err := store.ConfigureSharedPool(ctx, poolID, configured.Revision, candidates, requests, wrongPolicy); !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("wrong configuration policy err=%v", err)
	}
	unchanged, err := store.ReadSharedPool(ctx, poolID)
	if err != nil || unchanged.Revision != baseline.Revision || len(unchanged.Assignments) != len(baseline.Assignments) {
		t.Fatalf("invalid configuration changed state=%+v err=%v", unchanged, err)
	}

	assignments := make([]Assignment, 0, len(requests))
	counts := make(map[string]int, len(candidates))
	for _, request := range requests[:300] {
		assignment, err := store.AssignShared(ctx, request)
		if err != nil {
			t.Fatalf("assign %s: %v", request.UserID, err)
		}
		assignments = append(assignments, assignment)
		counts[assignment.CandidateID]++
	}
	for _, candidate := range candidates {
		if counts[candidate.ID] != 75 {
			t.Fatalf("candidate %s received %d assignments after 300 users, want 75", candidate.ID, counts[candidate.ID])
		}
	}
	state300, err := store.ReadSharedPool(ctx, poolID)
	if err != nil || len(state300.Assignments) != 300 || state300.Revision <= configured.Revision {
		t.Fatalf("state after 300 users=%+v err=%v", state300, err)
	}
	for _, request := range requests[300:] {
		assignment, assignErr := store.AssignShared(ctx, request)
		if assignErr != nil {
			t.Fatalf("assign %s after 300: %v", request.UserID, assignErr)
		}
		assignments = append(assignments, assignment)
		counts[assignment.CandidateID]++
	}
	for _, candidate := range candidates {
		if counts[candidate.ID] != 100 {
			t.Fatalf("candidate %s received %d assignments after 400 users, want 100", candidate.ID, counts[candidate.ID])
		}
	}
	state400, err := store.ReadSharedPool(ctx, poolID)
	if err != nil || len(state400.Assignments) != 400 || state400.Revision <= state300.Revision {
		t.Fatalf("state after 400 users=%+v err=%v", state400, err)
	}
	if _, err := store.AssignShared(ctx, sharedPoolRequest("user-401", "squad-a", poolID, product, protocol)); !errors.Is(err, ErrCapacity) {
		t.Fatalf("401st assignment err=%v, want ErrCapacity", err)
	}

	// Protocol is independent of the shared slot: the same user/pool keeps its ID.
	otherProtocol := sharedPoolRequest("user-0", "squad-a", poolID, product, "hysteria2")
	repeated, err := store.AssignShared(ctx, otherProtocol)
	if err != nil || repeated.ID != assignments[0].ID || repeated.CandidateID != assignments[0].CandidateID {
		t.Fatalf("other protocol assignment=%+v err=%v", repeated, err)
	}

	// A changed squad with an explicit product deny revokes only the reviewed row.
	changedRequest := requests[0]
	changedRequest.SquadID = "squad-b"
	changedRequest.ACL.DeniedProducts = sharedPoolBoolSet(product)
	changedRequests := sharedPoolRequestsClone(requests)
	changedRequests[0] = changedRequest
	revoked, err := store.RevokeShared(ctx, poolID, state400.Revision, []Assignment{assignments[0]}, changedRequests)
	if err != nil {
		t.Fatal(err)
	}
	if len(revoked.Assignments) != 399 {
		t.Fatalf("revoked assignments=%d, want 399", len(revoked.Assignments))
	}
	if _, err := store.AssignShared(ctx, changedRequest); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("revoked changed squad assignment err=%v", err)
	}
	afterRevoke, err := store.ReadSharedPool(ctx, poolID)
	if err != nil || len(afterRevoke.Assignments) != 399 || afterRevoke.Revision <= state400.Revision {
		t.Fatalf("state after revoke=%+v err=%v", afterRevoke, err)
	}

	// Exactly one of two concurrent callers can claim the released last slot.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, user := range []string{"race-a", "race-b"} {
		user := user
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, assignErr := store.AssignShared(ctx, sharedPoolRequest(user, "squad-a", poolID, product, protocol))
			results <- assignErr
		}()
	}
	wg.Wait()
	close(results)
	var successes, capacities int
	for assignErr := range results {
		switch {
		case assignErr == nil:
			successes++
		case errors.Is(assignErr, ErrCapacity):
			capacities++
		default:
			t.Fatalf("concurrent last-slot error=%v", assignErr)
		}
	}
	if successes != 1 || capacities != 1 {
		t.Fatalf("concurrent last-slot successes=%d capacity=%d", successes, capacities)
	}

	restarted := sharedFixtureStore(pool)
	restartedState, err := restarted.ReadSharedPool(ctx, poolID)
	if err != nil || restartedState.Revision <= afterRevoke.Revision || len(restartedState.Assignments) != 400 {
		t.Fatalf("restart state=%+v err=%v", restartedState, err)
	}

	t.Run("recovery_missing_address_two_batches", func(t *testing.T) {
		testSharedPoolRecovery(ctx, t, restarted)
	})
	t.Run("recovery_inventory_occupied_target_two_batches", func(t *testing.T) {
		testSharedPoolRecoveryWithOccupiedTarget(ctx, t, restarted)
	})
}

func testSharedPoolRecoveryWithOccupiedTarget(ctx context.Context, t *testing.T, store *Store) {
	t.Helper()
	const (
		poolID  = "shared-recovery-occupied-pool"
		product = "product-recovery-occupied"
	)
	failed := Candidate{ID: "occupied-recovery-failed", PoolID: poolID, NodeID: "node-occupied-failed", PublicIP: "14.14.14.14", Scope: ScopeShared, Weight: 1, Capacity: 2, SoftLimit: 2, Healthy: true, Confirmed: true, State: AddressConfirmed}
	requests := []Request{
		sharedPoolRequest("occupied-recovery-user-0", "squad-recovery", poolID, product, "xray"),
		sharedPoolRequest("occupied-recovery-user-1", "squad-recovery", poolID, product, "xray"),
	}
	policy := SharedPoolPolicy{PoolID: poolID, Defaults: SharedLimits{Soft: 3, Hard: 3}}
	state, err := store.ConfigureSharedPool(ctx, poolID, 0, []Candidate{failed}, requests, policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range requests {
		if _, err := store.AssignShared(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	state, err = store.ReadSharedPool(ctx, poolID)
	if err != nil || len(state.Assignments) != 2 {
		t.Fatalf("initial occupied recovery state=%+v err=%v", state, err)
	}
	target := Candidate{ID: "occupied-recovery-target", PoolID: poolID, NodeID: "node-occupied-target", PublicIP: "15.15.15.15", Scope: ScopeShared, Weight: 1, Capacity: 3, SoftLimit: 3, Healthy: true, Confirmed: true, State: AddressConfirmed}
	lostCatalog := []Candidate{
		{ID: failed.ID, PoolID: poolID, NodeID: failed.NodeID, PublicIP: failed.PublicIP, Scope: ScopeShared, Weight: 1, Capacity: 2, SoftLimit: 2, Healthy: false, Confirmed: false, State: AddressUnverified},
		target,
	}
	state, err = store.ConfigureSharedPool(ctx, poolID, state.Revision, lostCatalog, requests, policy)
	if err != nil {
		t.Fatal(err)
	}
	occupied := sharedPoolRequest("occupied-recovery-existing", "squad-recovery", poolID, product, "xray")
	occupiedRow, err := store.AssignShared(ctx, occupied)
	if err != nil || occupiedRow.CandidateID != target.ID {
		t.Fatalf("occupied target assignment=%+v err=%v", occupiedRow, err)
	}

	now := time.Now().UTC()
	inventory := addressinventory.Inventory{NodeID: failed.NodeID, Status: "ready", ObservedAt: now.Add(-time.Second).Format(time.RFC3339Nano)}
	preview, err := store.PreviewRecoveryWithInventory(ctx, poolID, failed.ID, inventory, now, requests)
	if err != nil || len(preview.Moves) != 2 || preview.LostID != failed.ID {
		t.Fatalf("occupied target preview=%+v err=%v", preview, err)
	}
	hookCalls := 0
	var hookTime time.Time
	hook := func(ctx context.Context, tx pgx.Tx, before, after SharedState, moves []SharedMove) error {
		hookCalls++
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&hookTime); err != nil {
			return err
		}
		if after.Revision <= before.Revision || len(moves) != 1 {
			t.Fatalf("hook before=%+v after=%+v moves=%+v", before, after, moves)
		}
		return nil
	}
	first, err := store.CommitRecoveryBatchWithInventory(ctx, preview, inventory, now, requests, 1, time.Hour, hook)
	if err != nil || len(first.Assignments) != 3 {
		t.Fatalf("first occupied recovery batch=%+v err=%v", first, err)
	}
	if hookTime.IsZero() || first.NextBatchAt.Before(hookTime.Add(time.Hour)) {
		t.Fatal("batch cooldown elapsed during the commit hook")
	}
	if _, err := store.pool.Exec(ctx, "UPDATE panel.shared_exit_pools SET next_batch_at = 'epoch'::timestamptz WHERE pool_id = $1", poolID); err != nil {
		t.Fatal(err)
	}
	nextNow := time.Now().UTC()
	nextInventory := inventory
	nextInventory.ObservedAt = nextNow.Add(-time.Second).Format(time.RFC3339Nano)
	secondPreview, err := store.PreviewRecoveryWithInventory(ctx, poolID, failed.ID, nextInventory, nextNow, requests)
	if err != nil || len(secondPreview.Moves) != 1 || secondPreview.Revision <= preview.Revision {
		t.Fatalf("second occupied recovery preview=%+v err=%v", secondPreview, err)
	}
	final, err := store.CommitRecoveryBatchWithInventory(ctx, secondPreview, nextInventory, nextNow, requests, 1, time.Second, hook)
	if err != nil || len(final.Assignments) != 3 || hookCalls != 2 {
		t.Fatalf("second occupied recovery batch=%+v err=%v hooks=%d", final, err, hookCalls)
	}
	if candidate := findSharedCandidate(final.Candidates, target.ID); !candidate.Healthy || candidate.PublicIP != target.PublicIP {
		t.Fatalf("healthy target changed=%+v", candidate)
	}
	for _, assignment := range final.Assignments {
		if assignment.CandidateID == failed.ID {
			t.Fatalf("lost candidate still occupied=%+v", assignment)
		}
	}
}

func testSharedPoolRecovery(ctx context.Context, t *testing.T, store *Store) {
	t.Helper()
	const (
		poolID  = "shared-recovery-pool"
		product = "product-recovery"
	)
	failed := Candidate{ID: "recovery-failed", PoolID: poolID, NodeID: "node-failed", PublicIP: "11.11.11.11", Scope: ScopeShared, Weight: 1, Capacity: 4, SoftLimit: 4, Healthy: true, Confirmed: true, State: AddressConfirmed}
	initial := []Candidate{failed}
	requests := make([]Request, 0, 4)
	for i := 0; i < 4; i++ {
		requests = append(requests, sharedPoolRequest("recovery-user-"+strconv.Itoa(i), "squad-recovery", poolID, product, "xray"))
	}
	policy := SharedPoolPolicy{PoolID: poolID, Defaults: SharedLimits{Soft: 4, Hard: 4}}
	state, err := store.ConfigureSharedPool(ctx, poolID, 0, initial, requests, policy)
	if err != nil {
		t.Fatal(err)
	}
	assignments := make([]Assignment, 0, len(requests))
	for _, request := range requests {
		assignment, assignErr := store.AssignShared(ctx, request)
		if assignErr != nil {
			t.Fatal(assignErr)
		}
		assignments = append(assignments, assignment)
	}
	if len(assignments) != 4 {
		t.Fatalf("initial recovery assignments=%d", len(assignments))
	}
	state, err = store.ReadSharedPool(ctx, poolID)
	if err != nil || len(state.Assignments) != 4 || state.Revision <= 0 {
		t.Fatalf("fresh recovery state after assignments=%+v err=%v", state, err)
	}

	missing := []Candidate{
		{ID: failed.ID, PoolID: poolID, NodeID: failed.NodeID, Scope: ScopeShared, Weight: 1, Capacity: 4, SoftLimit: 4, Healthy: false, Confirmed: false, State: AddressUnverified},
		{ID: "recovery-target-a", PoolID: poolID, NodeID: "node-target-a", PublicIP: "12.12.12.12", Scope: ScopeShared, Weight: 1, Capacity: 2, SoftLimit: 2, Healthy: true, Confirmed: true, State: AddressConfirmed},
		{ID: "recovery-target-b", PoolID: poolID, NodeID: "node-target-b", PublicIP: "13.13.13.13", Scope: ScopeShared, Weight: 1, Capacity: 2, SoftLimit: 2, Healthy: true, Confirmed: true, State: AddressConfirmed},
	}
	state, err = store.ConfigureSharedPool(ctx, poolID, state.Revision, missing, requests, policy)
	if err != nil {
		t.Fatal(err)
	}
	failedCandidate := findSharedCandidate(state.Candidates, failed.ID)
	if failedCandidate.PublicIP != failed.PublicIP || failedCandidate.Healthy || failedCandidate.Confirmed || failedCandidate.State != AddressUnverified {
		t.Fatalf("missing address was not retained unhealthy: %+v", failedCandidate)
	}

	preview, err := store.PreviewRecovery(ctx, poolID, failed.ID, requests)
	if err != nil || len(preview.Moves) != 4 || preview.PoolID != poolID || preview.FailedID != failed.ID || preview.Digest == "" {
		t.Fatalf("preview=%+v err=%v", preview, err)
	}
	oldRevision := state.Revision
	tampered := preview
	tampered.Moves = append([]SharedMove(nil), preview.Moves...)
	originalMove := preview.Moves[0]
	tampered.Moves[0].After.CandidateID = "tampered-candidate"
	if preview.Moves[0] != originalMove {
		t.Fatal("tampered.Moves mutated preview.Moves")
	}
	tampered.Digest = "tampered"
	if _, err := store.CommitRecoveryBatch(ctx, tampered, requests, 2, time.Second); !errors.Is(err, ErrConflict) {
		t.Fatalf("tampered preview err=%v", err)
	}
	ctxCanceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.CommitRecoveryBatch(ctxCanceled, preview, requests, 2, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled recovery err=%v", err)
	}
	// The ACL is checked against the active reviewed plan before any batch commits.
	tamperedRequests := sharedPoolRequestsClone(requests)
	tamperedRequests[0].ACL.DeniedProducts = sharedPoolBoolSet(product)
	if _, err := store.CommitRecoveryBatch(ctx, preview, tamperedRequests, 2, time.Second); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("changed ACL preview err=%v, want ErrNoAccess", err)
	}
	fingerprintRequests := sharedPoolRequestsClone(requests)
	fingerprintRequests[0].Protocol = "hysteria2"
	if _, err := store.CommitRecoveryBatch(ctx, preview, fingerprintRequests, 2, time.Second); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed allowed ACL fingerprint err=%v, want ErrConflict", err)
	}
	unchanged, err := store.ReadSharedPool(ctx, poolID)
	if err != nil || unchanged.Revision != oldRevision || len(unchanged.Assignments) != 4 {
		t.Fatalf("failed recovery attempt changed state=%+v err=%v", unchanged, err)
	}

	first, err := store.CommitRecoveryBatch(ctx, preview, requests, 2, time.Hour)
	if err != nil || len(first.Assignments) != 4 {
		t.Fatalf("first batch state=%+v err=%v", first, err)
	}
	if _, err := store.CommitRecoveryBatch(ctx, preview, requests, 2, time.Second); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale preview err=%v", err)
	}
	restarted := sharedFixtureStore(store.pool)
	secondPreview, err := restarted.PreviewRecovery(ctx, poolID, failed.ID, requests)
	if err != nil || len(secondPreview.Moves) != 2 {
		t.Fatalf("second preview=%+v err=%v", secondPreview, err)
	}
	if _, err := restarted.CommitRecoveryBatch(ctx, secondPreview, requests, 2, time.Second); !errors.Is(err, ErrConflict) {
		t.Fatalf("cooldown after restart err=%v", err)
	}
	if _, err := store.pool.Exec(ctx, "UPDATE panel.shared_exit_pools SET next_batch_at = 'epoch'::timestamptz WHERE pool_id = $1", poolID); err != nil {
		t.Fatal(err)
	}
	final, err := restarted.CommitRecoveryBatch(ctx, secondPreview, requests, 2, time.Second)
	if err != nil || len(final.Assignments) != 4 {
		t.Fatalf("second batch state=%+v err=%v", final, err)
	}
	for _, assignment := range final.Assignments {
		if assignment.CandidateID == failed.ID {
			t.Fatalf("failed candidate still assigned: %+v", assignment)
		}
	}
}

func sharedPoolCandidates(pool string) []Candidate {
	return []Candidate{
		{ID: "shared-a", PoolID: pool, NodeID: "node-shared-a", PublicIP: "1.1.1.1", Scope: ScopeShared, Weight: 1, Capacity: 100, SoftLimit: 50, Healthy: true, Confirmed: true, State: AddressConfirmed},
		{ID: "shared-b", PoolID: pool, NodeID: "node-shared-b", PublicIP: "8.8.8.8", Scope: ScopeShared, Weight: 1, Capacity: 100, SoftLimit: 50, Healthy: true, Confirmed: true, State: AddressConfirmed},
		{ID: "shared-c", PoolID: pool, NodeID: "node-shared-c", PublicIP: "9.9.9.9", Scope: ScopeShared, Weight: 1, Capacity: 100, SoftLimit: 50, Healthy: true, Confirmed: true, State: AddressConfirmed},
		{ID: "shared-d", PoolID: pool, NodeID: "node-shared-d", PublicIP: "4.2.2.2", Scope: ScopeShared, Weight: 1, Capacity: 100, SoftLimit: 50, Healthy: true, Confirmed: true, State: AddressConfirmed},
	}
}

func sharedPoolRequest(user, squad, pool, product, protocol string) Request {
	return Request{UserID: user, SquadID: squad, PoolID: pool, Product: product, Protocol: protocol, ACL: ACL{BaseProducts: sharedPoolBoolSet(product)}}
}

func sharedPoolBoolSet(value string) map[string]bool { return map[string]bool{value: true} }

func sharedPoolRequestsClone(requests []Request) []Request {
	clone := make([]Request, len(requests))
	copy(clone, requests)
	for i := range clone {
		clone[i].ACL.BaseProducts = cloneBoolSet(clone[i].ACL.BaseProducts)
		clone[i].ACL.DeniedProducts = cloneBoolSet(clone[i].ACL.DeniedProducts)
		clone[i].ACL.GroupProducts = cloneBoolSet(clone[i].ACL.GroupProducts)
		clone[i].ACL.PersonalProducts = cloneBoolSet(clone[i].ACL.PersonalProducts)
		clone[i].ACL.GroupResourceIDs = cloneBoolSet(clone[i].ACL.GroupResourceIDs)
		clone[i].ACL.PersonalIDs = cloneBoolSet(clone[i].ACL.PersonalIDs)
		clone[i].ACL.DedicatedNodeIDs = cloneBoolSet(clone[i].ACL.DedicatedNodeIDs)
	}
	return clone
}

func cloneBoolSet(values map[string]bool) map[string]bool {
	if values == nil {
		return nil
	}
	clone := make(map[string]bool, len(values))
	for key, value := range values {
		clone[key] = value
	}
	return clone
}

func findSharedCandidate(candidates []Candidate, id string) Candidate {
	for _, candidate := range candidates {
		if candidate.ID == id {
			return candidate
		}
	}
	return Candidate{ID: id}
}
