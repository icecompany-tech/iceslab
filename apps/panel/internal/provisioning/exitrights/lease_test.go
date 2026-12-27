package exitrights

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func leaseTestInput(operation, user string, now time.Time) LeaseRequest {
	candidate := testCandidate("private-ip", "pool", ScopePersonal)
	candidate.OwnerID = user
	return LeaseRequest{
		OperationKey: operation,
		Request:      Request{UserID: user, PoolID: "pool", Product: "private", Protocol: "vless", ACL: ACL{PersonalProducts: boolSet("private"), PersonalIDs: boolSet(candidate.ID)}},
		Candidate:    candidate, TTL: time.Minute, Quarantine: time.Minute, Now: now,
	}
}

func TestLeaseReserveApplyBothReceiptsAndExternalIPActivate(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	lease, err := manager.Reserve(leaseTestInput("op-1", "user", now))
	if err != nil || lease.State != LeaseReserved || lease.Version != 1 {
		t.Fatalf("reserve=%+v err=%v", lease, err)
	}
	entry := ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideEntry, PublicIP: lease.PublicIP}
	lease, err = manager.Apply(entry, now)
	if err != nil || lease.State != LeaseApplying || len(lease.Applied) != 1 {
		t.Fatalf("entry apply=%+v err=%v", lease, err)
	}
	if _, err := manager.Apply(ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: "2.2.2.2"}, now); !errors.Is(err, ErrIPMismatch) {
		t.Fatalf("mismatched exit IP err=%v", err)
	}
	exit := ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: lease.PublicIP}
	lease, err = manager.Apply(exit, now)
	if err != nil || len(lease.Applied) != 2 {
		t.Fatalf("exit apply=%+v err=%v", lease, err)
	}
	if _, err := manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: "2.2.2.2"}); !errors.Is(err, ErrIPMismatch) {
		t.Fatalf("mismatched external IP err=%v", err)
	}
	lease, err = manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil || lease.ExternalIP != lease.PublicIP {
		t.Fatalf("external confirmation=%+v err=%v", lease, err)
	}
	if _, err := manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: "2.2.2.2"}); !errors.Is(err, ErrIPMismatch) {
		t.Fatalf("post-confirmation mismatch err=%v", err)
	}
	if _, err := manager.Activate(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("activate after cleared proof err=%v", err)
	}
	lease, err = manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Activate(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil || lease.State != LeaseActive || lease.Version != 2 {
		t.Fatalf("activate=%+v err=%v", lease, err)
	}
	// A repeated receipt from the old operation version cannot mutate active state.
	if _, err := manager.Apply(entry, now); !errors.Is(err, ErrLeaseStale) {
		t.Fatalf("stale receipt err=%v", err)
	}
}

func TestLeasePauseRenewResumeAndMaterialCannotBeReusedAfterACLChange(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	lease, err := manager.Reserve(leaseTestInput("op-pause", "user", now))
	if err != nil {
		t.Fatal(err)
	}
	changedTTL := leaseTestInput("op-pause", "user", now)
	changedTTL.TTL = 2 * time.Minute
	if _, err := manager.Reserve(changedTTL); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("changed TTL replay err=%v", err)
	}
	changedUser := leaseTestInput("op-pause", "other-user", now)
	if _, err := manager.Reserve(changedUser); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("changed user replay err=%v", err)
	}
	lease = activateTestLease(t, manager, lease, now)
	lease, err = manager.Pause(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version})
	if err != nil || lease.State != LeasePaused {
		t.Fatalf("pause=%+v err=%v", lease, err)
	}
	pausedVersion := lease.Version
	lease, err = manager.Renew(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, 2*time.Minute, now.Add(10*time.Second))
	if err != nil || lease.State != LeasePaused || !lease.ExpiresAt.Equal(now.Add(130*time.Second)) {
		t.Fatalf("renew paused=%+v err=%v", lease, err)
	}
	lease, err = manager.Resume(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now.Add(20*time.Second))
	if err != nil || lease.State != LeaseActive {
		t.Fatalf("resume=%+v err=%v", lease, err)
	}
	if _, err := manager.Pause(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: pausedVersion}); !errors.Is(err, ErrLeaseStale) {
		t.Fatalf("old pause version err=%v", err)
	}
	changed := leaseTestInput("op-pause", "user", now)
	changed.Request.Product = "different"
	changed.Request.ACL = ACL{PersonalProducts: boolSet("different"), PersonalIDs: boolSet(changed.Candidate.ID)}
	if _, err := manager.Reserve(changed); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("changed material with same op key err=%v", err)
	}
	oldAction := LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
	denied := changed
	denied.Request.Product = "not-authorized"
	denied.Request.ACL = ACL{}
	updated, err := manager.Reauthorize(oldAction, denied.Request)
	if !errors.Is(err, ErrNoAccess) || updated.State != LeaseWithdrawing {
		t.Fatalf("denied reauthorization lease=%+v err=%v", updated, err)
	}
	if _, err := manager.Pause(oldAction); !errors.Is(err, ErrLeaseStale) {
		t.Fatalf("old action after ACL denial err=%v", err)
	}
}

func TestLeaseRevokeRequiresBothReliableCleanupBeforeReleaseAndAllowsRecovery(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	lease, err := manager.Reserve(leaseTestInput("op-revoke", "user", now))
	if err != nil {
		t.Fatal(err)
	}
	lease = activateTestLease(t, manager, lease, now)
	lease, err = manager.Revoke(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version})
	if err != nil || lease.State != LeaseWithdrawing {
		t.Fatalf("revoke=%+v err=%v", lease, err)
	}
	entry := CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideEntry, PublicIP: lease.PublicIP, SessionsClosed: true, ForwardsClosed: true}
	lease, err = manager.Cleanup(entry)
	if err != nil || lease.State != LeaseWithdrawing || len(lease.Cleaned) != 1 {
		t.Fatalf("first cleanup=%+v err=%v", lease, err)
	}
	if _, err := manager.Release(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}); !errors.Is(err, ErrCleanupIncomplete) {
		t.Fatalf("early release err=%v", err)
	}
	if _, err := manager.Cleanup(CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: lease.PublicIP, SessionsClosed: true, ForwardsClosed: false}); !errors.Is(err, ErrCleanupIncomplete) {
		t.Fatalf("incomplete exit cleanup err=%v", err)
	}
	lease, err = manager.Cleanup(CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: lease.PublicIP, SessionsClosed: true, ForwardsClosed: true})
	if err != nil || lease.State != LeaseQuarantine {
		t.Fatalf("quarantine=%+v err=%v", lease, err)
	}
	if _, err := manager.Release(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Now: lease.QuarantineUntil.Add(-time.Nanosecond)}); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("early quarantine release err=%v", err)
	}
	lease, err = manager.Release(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Now: lease.QuarantineUntil})
	if err != nil || lease.State != LeaseReleased {
		t.Fatalf("release=%+v err=%v", lease, err)
	}
	if _, err := manager.Reserve(leaseTestInput("op-revoke", "user", now.Add(time.Minute))); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("released operation-key replay err=%v", err)
	}
	recovered := leaseTestInput("op-recovered", "user", now.Add(time.Minute))
	if _, err := manager.Reserve(recovered); err != nil {
		t.Fatalf("reserve after reliable cleanup err=%v", err)
	}
}

func TestLeaseReauthorizeInvalidatesPreviousReceipts(t *testing.T) {
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	lease, err := manager.Reserve(leaseTestInput("op-reauthorize-receipts", "user", now))
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Apply(ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideEntry, PublicIP: lease.PublicIP}, now)
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Apply(ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: lease.PublicIP}, now)
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Activate(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil {
		t.Fatal(err)
	}
	reauthorized := leaseTestInput("new-material", "user", now)
	reauthorized.Request.SquadID = lease.SquadID
	reauthorized.Request.Product = lease.Product
	reauthorized.Request.Protocol = "new-protocol"
	reauthorized.Request.ACL.PersonalIDs = boolSet(lease.CandidateID)
	updated, err := manager.Reauthorize(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, reauthorized.Request)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Applied) != 0 || updated.ExternalIP != "" || updated.Version != lease.Version+1 {
		t.Fatalf("reauthorization retained old proof: %+v", updated)
	}
	if _, err := manager.Activate(LeaseAction{LeaseID: updated.ID, OperationKey: updated.OperationKey, Version: updated.Version}, now); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("activation without fresh receipts err=%v", err)
	}
}

func TestDurableReplayRequiresCurrentCatalogAndTrustedCleanupTime(t *testing.T) {
	lease := Lease{CandidateID: "candidate", PublicIP: "8.8.8.8", resource: Candidate{
		ID: "candidate", PoolID: "pool", NodeID: "node", PublicIP: "8.8.8.8", Scope: ScopePersonal,
		OwnerID: "owner", Weight: 1, Capacity: 1, Healthy: true, Confirmed: true, State: AddressConfirmed,
	}}
	request := LeaseRequest{Candidate: lease.resource}
	if _, err := validateReplayCandidate(request, lease); err != nil {
		t.Fatalf("current catalog candidate rejected: %v", err)
	}
	missing := request
	missing.Candidate.ID = "gone"
	if _, err := validateReplayCandidate(missing, lease); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("disappeared candidate err=%v", err)
	}
	changedOwner := request
	changedOwner.Candidate.OwnerID = "other-owner"
	if _, err := validateReplayCandidate(changedOwner, lease); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("changed owner err=%v", err)
	}
	unhealthy := request
	unhealthy.Candidate.Healthy = false
	if _, err := validateReplayCandidate(unhealthy, lease); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("unhealthy candidate err=%v", err)
	}
	if replayableLeaseState(LeaseQuarantine) {
		t.Fatal("quarantine must not be replayable")
	}
	trusted := trustedCleanupReceipt(CleanupReceipt{At: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)}, time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC))
	if !trusted.At.Equal(time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("caller supplied cleanup time was trusted: %v", trusted.At)
	}
	manager := NewLeaseManager()
	input := leaseTestInput("op-cleanup-order", "cleanup-user", time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC))
	created, err := manager.Reserve(input)
	if err != nil {
		t.Fatal(err)
	}
	created, err = manager.Revoke(LeaseAction{LeaseID: created.ID, OperationKey: created.OperationKey, Version: created.Version})
	if err != nil {
		t.Fatal(err)
	}
	created, err = manager.Cleanup(CleanupReceipt{LeaseID: created.ID, OperationKey: created.OperationKey, Version: created.Version, Side: LeaseSideEntry, PublicIP: created.PublicIP, SessionsClosed: true, ForwardsClosed: true, At: time.Date(2026, 12, 27, 10, 4, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	created, err = manager.Cleanup(CleanupReceipt{LeaseID: created.ID, OperationKey: created.OperationKey, Version: created.Version, Side: LeaseSideExit, PublicIP: created.PublicIP, SessionsClosed: true, ForwardsClosed: true, At: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if !created.QuarantineUntil.Equal(time.Date(2026, 12, 27, 10, 4, 0, 0, time.UTC).Add(input.Quarantine)) {
		t.Fatalf("quarantine used older ACK: %v", created.QuarantineUntil)
	}
}

func TestLeaseManagerReserveReplayRequiresCurrentCandidateAndLeaseTerms(t *testing.T) {
	manager := NewLeaseManager()
	base := leaseTestInput("op-manager-replay", "manager-user", time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC))
	created, err := manager.Reserve(base)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := manager.Reserve(base); err != nil || replay.ID != created.ID {
		t.Fatalf("manager replay: lease=%+v err=%v", replay, err)
	}
	changedTTL := base
	changedTTL.TTL += time.Second
	if _, err := manager.Reserve(changedTTL); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("manager changed TTL replay err=%v", err)
	}
	changedQuarantine := base
	changedQuarantine.Quarantine += time.Second
	if _, err := manager.Reserve(changedQuarantine); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("manager changed quarantine replay err=%v", err)
	}
	missing := base
	missing.Candidates = []Candidate{{ID: "different-candidate"}}
	if _, err := manager.Reserve(missing); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("manager missing catalog candidate replay err=%v", err)
	}
	changedCandidate := base
	changedCandidate.Candidate.Healthy = false
	if _, err := manager.Reserve(changedCandidate); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("manager unhealthy catalog replay err=%v", err)
	}
	if _, err := manager.Revoke(LeaseAction{LeaseID: created.ID, OperationKey: created.OperationKey, Version: created.Version}); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reserve(base); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("manager withdrawing replay err=%v", err)
	}
}

func TestLeaseExpiryBlocksApplyAndRequiresCleanup(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	input := leaseTestInput("op-expiry", "user", now)
	input.TTL = time.Second
	lease, err := manager.Reserve(input)
	if err != nil {
		t.Fatal(err)
	}
	apply := ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideEntry, PublicIP: lease.PublicIP}
	if _, err := manager.Apply(apply, now.Add(2*time.Second)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired apply err=%v", err)
	}
	lease, err = manager.Expire(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now.Add(2*time.Second))
	if err != nil || lease.State != LeaseWithdrawing {
		t.Fatalf("expire=%+v err=%v", lease, err)
	}
	if _, err := manager.Apply(apply, now.Add(2*time.Second)); !errors.Is(err, ErrLeaseStale) {
		t.Fatalf("stale apply after expiry err=%v", err)
	}
}

func TestConcurrentPrivateReservationHasOneOwner(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	first := leaseTestInput("op-a", "user-a", now)
	second := leaseTestInput("op-b", "user-b", now)
	second.Candidate.OwnerID = "user-a"
	second.Request.UserID = "user-a"
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, input := range []LeaseRequest{first, second} {
		wg.Add(1)
		go func(input LeaseRequest) {
			defer wg.Done()
			_, err := manager.Reserve(input)
			results <- err
		}(input)
	}
	wg.Wait()
	close(results)
	var success, conflict int
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrLeaseConflict):
			conflict++
		default:
			t.Fatalf("unexpected reservation error=%v", err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
}

func TestLeaseManagerUsesCanonicalPublicIPAcrossCandidateIDs(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	manager := NewLeaseManager()
	first := leaseTestInput("op-ip-a", "user-a", now)
	second := leaseTestInput("op-ip-b", "user-b", now)
	second.Candidate.ID = "different-id"
	second.Candidate.OwnerID = "user-b"
	second.Request.UserID = "user-b"
	second.Request.ACL.PersonalIDs = boolSet("different-id")
	if _, err := manager.Reserve(first); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Reserve(second); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("same public IP with different candidate ID err=%v", err)
	}
	shared := leaseTestInput("op-ip-shared", "user-c", now)
	shared.Candidate.ID = "shared-id"
	shared.Candidate.Scope = ScopeShared
	shared.Candidate.OwnerID = ""
	shared.Request.UserID = "user-c"
	shared.Request.ACL = ACL{BaseProducts: boolSet("private")}
	if _, err := manager.Reserve(shared); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("personal held then shared same IP err=%v", err)
	}
	reverse := NewLeaseManager()
	if _, err := reverse.Reserve(shared); err != nil {
		t.Fatal(err)
	}
	personal := leaseTestInput("op-ip-personal", "user-d", now)
	personal.Candidate.PublicIP = shared.Candidate.PublicIP
	if _, err := reverse.Reserve(personal); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("shared held then personal same IP err=%v", err)
	}
	nodeManager := NewLeaseManager()
	nodeShared := shared
	nodeShared.OperationKey = "op-node-shared"
	nodeShared.Candidate.PublicIP = "1.1.1.9"
	nodeShared.Candidate.NodeID = "node-overlap"
	if _, err := nodeManager.Reserve(nodeShared); err != nil {
		t.Fatal(err)
	}
	nodeDedicated := leaseTestInput("op-node-dedicated", "user-e", now)
	nodeDedicated.Candidate.PublicIP = "1.1.1.10"
	nodeDedicated.Candidate.NodeID = "node-overlap"
	nodeDedicated.Candidate.Scope = ScopeDedicated
	nodeDedicated.Request.ACL = ACL{PersonalProducts: boolSet("private"), DedicatedNodeIDs: boolSet("node-overlap")}
	if _, err := nodeManager.Reserve(nodeDedicated); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("dedicated node overlap err=%v", err)
	}
}

func TestLeaseReserveRequiresExplicitChoiceForEqualPrivateRights(t *testing.T) {
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	first := testCandidate("private-a", "pool", ScopePersonal)
	second := testCandidate("private-b", "pool", ScopePersonal)
	first.OwnerID, second.OwnerID = "user", "user"
	request := Request{UserID: "user", PoolID: "pool", Product: "private", ACL: ACL{PersonalProducts: boolSet("private"), PersonalIDs: boolSet(first.ID, second.ID)}}
	manager := NewLeaseManager()
	if _, err := manager.Reserve(LeaseRequest{OperationKey: "op-choice", Request: request, Candidates: []Candidate{first, second}, TTL: time.Minute, Quarantine: time.Minute, Now: now}); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("implicit equal private choice err=%v", err)
	}
	lease, err := manager.Reserve(LeaseRequest{OperationKey: "op-choice-explicit", Request: request, Candidate: first, Candidates: []Candidate{first, second}, TTL: time.Minute, Quarantine: time.Minute, Now: now})
	if err != nil || lease.CandidateID != first.ID {
		t.Fatalf("explicit private choice lease=%+v err=%v", lease, err)
	}
}

func activateTestLease(t *testing.T, manager *LeaseManager, lease Lease, now time.Time) Lease {
	t.Helper()
	entry := ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideEntry, PublicIP: lease.PublicIP}
	var err error
	lease, err = manager.Apply(entry, now)
	if err != nil {
		t.Fatal(err)
	}
	exit := ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: LeaseSideExit, PublicIP: lease.PublicIP}
	lease, err = manager.Apply(exit, now)
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.ConfirmExternalIP(ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = manager.Activate(LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}
