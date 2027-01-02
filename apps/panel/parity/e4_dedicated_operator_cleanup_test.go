package parity_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func checkDedicatedOperatorCleanup(t *testing.T, f productAccessOperator, x productAccessFixture, assignmentID uuid.UUID) {
	t.Helper()

	var productID, userID, leaseID uuid.UUID
	var assignmentLeaseVersion int64
	if err := f.pool.QueryRow(f.ctx, `SELECT product_id,user_id,lease_id,lease_version
FROM panel.product_access_assignments WHERE id=$1`, assignmentID).Scan(&productID, &userID, &leaseID, &assignmentLeaseVersion); err != nil {
		t.Fatal("read dedicated cleanup assignment")
	}
	if userID != x.userA || leaseID == uuid.Nil || assignmentLeaseVersion <= 0 {
		t.Fatal("dedicated cleanup assignment is not owned by the fixture user")
	}

	var leaseIDText, operationKey, leaseState, leaseUser, leaseProduct, leaseScope, publicIP string
	var leaseVersion int64
	if err := f.pool.QueryRow(f.ctx, `SELECT id::text,operation_key,version,state,user_id,product,resource_scope,host(public_ip)
FROM panel.exit_leases WHERE id=$1`, leaseID).Scan(&leaseIDText, &operationKey, &leaseVersion, &leaseState, &leaseUser, &leaseProduct, &leaseScope, &publicIP); err != nil {
		t.Fatal("read dedicated cleanup lease")
	}
	if leaseIDText != leaseID.String() || leaseUser != x.userA.String() || leaseProduct != productID.String() ||
		leaseScope != string(exitrights.ScopeDedicated) || leaseState != string(exitrights.LeaseWithdrawing) ||
		leaseVersion != assignmentLeaseVersion || leaseVersion <= 0 {
		t.Fatal("dedicated cleanup lease linkage is not exact")
	}

	read := func(wantLeaseVersion int64, wantState string) {
		t.Helper()
		status, body := f.request(t, true, http.MethodGet, "/api/product-access/assignments/"+assignmentID.String()+"/dedicated-node", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("read dedicated cleanup state: HTTP %d (%s)", status, responseError(body))
		}
		assertDedicatedOperatorRead(t, body, 3, wantLeaseVersion, wantState)
	}

	read(leaseVersion, string(exitrights.LeaseWithdrawing))
	store := exitrights.NewStore(f.pool)
	action := exitrights.LeaseAction{LeaseID: leaseIDText, OperationKey: operationKey, Version: uint64(leaseVersion)}
	if _, err := store.Release(f.ctx, action); !errors.Is(err, exitrights.ErrCleanupIncomplete) {
		t.Fatal("release before cleanup was accepted")
	}
	read(leaseVersion, string(exitrights.LeaseWithdrawing))

	wrongIP := exitrights.CleanupReceipt{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: uint64(leaseVersion),
		Side: exitrights.LeaseSideEntry, PublicIP: "1.1.1.1", SessionsClosed: true, ForwardsClosed: true,
	}
	if _, err := store.Cleanup(f.ctx, wrongIP); !errors.Is(err, exitrights.ErrInvalidRequest) {
		t.Fatal("cleanup with a foreign public IP was accepted")
	}
	stale := wrongIP
	stale.PublicIP = publicIP
	stale.Version--
	if _, err := store.Cleanup(f.ctx, stale); !errors.Is(err, exitrights.ErrLeaseStale) {
		t.Fatal("stale cleanup receipt was accepted")
	}
	incomplete := stale
	incomplete.Version = uint64(leaseVersion)
	incomplete.SessionsClosed = false
	if _, err := store.Cleanup(f.ctx, incomplete); !errors.Is(err, exitrights.ErrCleanupIncomplete) {
		t.Fatal("incomplete cleanup receipt was accepted")
	}
	read(leaseVersion, string(exitrights.LeaseWithdrawing))

	first := exitrights.CleanupReceipt{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: uint64(leaseVersion),
		Side: exitrights.LeaseSideEntry, PublicIP: publicIP, SessionsClosed: true, ForwardsClosed: true,
	}
	cleaned, err := store.Cleanup(f.ctx, first)
	if err != nil || cleaned.Version != uint64(leaseVersion) || cleaned.State != exitrights.LeaseWithdrawing || len(cleaned.Cleaned) != 1 {
		t.Fatal("first dedicated cleanup receipt did not remain withdrawing")
	}
	read(leaseVersion, string(exitrights.LeaseWithdrawing))
	if _, err := store.Release(f.ctx, action); !errors.Is(err, exitrights.ErrCleanupIncomplete) {
		t.Fatal("release after only one cleanup was accepted")
	}

	replayed, err := store.Cleanup(f.ctx, first)
	if err != nil || replayed.Version != uint64(leaseVersion) || len(replayed.Cleaned) != 1 {
		t.Fatal("cleanup receipt replay was not idempotent")
	}
	read(leaseVersion, string(exitrights.LeaseWithdrawing))

	store = exitrights.NewStore(f.pool)
	second := first
	second.Side = exitrights.LeaseSideExit
	quarantined, err := store.Cleanup(f.ctx, second)
	if err != nil || quarantined.Version != uint64(leaseVersion+1) || quarantined.State != exitrights.LeaseQuarantine || len(quarantined.Cleaned) != 2 || quarantined.QuarantineUntil.IsZero() {
		t.Fatal("second dedicated cleanup receipt did not enter quarantine")
	}
	read(leaseVersion+1, string(exitrights.LeaseQuarantine))

	if _, err := store.Release(f.ctx, exitrights.LeaseAction{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: quarantined.Version, Now: quarantined.QuarantineUntil.Add(time.Hour),
	}); !errors.Is(err, exitrights.ErrLeaseState) {
		t.Fatal("future release time bypassed quarantine")
	}
	read(leaseVersion+1, string(exitrights.LeaseQuarantine))

	waitFor := time.Until(quarantined.QuarantineUntil.Add(200 * time.Millisecond))
	if waitFor > 3*time.Second {
		t.Fatal("dedicated quarantine deadline is outside the bounded test window")
	}
	if waitFor > 0 {
		timer := time.NewTimer(waitFor)
		select {
		case <-timer.C:
		case <-f.ctx.Done():
			timer.Stop()
			t.Fatal("waiting for dedicated quarantine deadline: context expired")
		}
	}
	if _, err := store.Release(f.ctx, exitrights.LeaseAction{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: quarantined.Version, Now: quarantined.QuarantineUntil.Add(-time.Microsecond),
	}); !errors.Is(err, exitrights.ErrLeaseState) {
		t.Fatal("release before the exact quarantine boundary was accepted")
	}
	read(leaseVersion+1, string(exitrights.LeaseQuarantine))

	// Fault injection in this runner's fresh PG cluster only. A pair of
	// rows alone is not evidence that forwarding was actually closed.
	f.exec("UPDATE panel.exit_lease_cleanups SET forwards_closed=false WHERE lease_id=$1 AND side='exit'", leaseID)
	if _, err := exitrights.NewStore(f.pool).Release(f.ctx, exitrights.LeaseAction{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: quarantined.Version, Now: quarantined.QuarantineUntil,
	}); !errors.Is(err, exitrights.ErrCleanupIncomplete) {
		t.Fatal("reloaded incomplete exit evidence permitted dedicated release")
	}
	read(leaseVersion+1, string(exitrights.LeaseQuarantine))
	var retained bool
	if err := f.pool.QueryRow(f.ctx, `SELECT
		(SELECT count(*) FROM panel.exit_lease_cleanups WHERE lease_id=$1)=2 AND
		EXISTS(SELECT FROM panel.exit_lease_node_locks WHERE lease_id=$1 AND dedicated) AND
		EXISTS(SELECT FROM panel.exit_lease_address_claims WHERE lease_id=$1 AND public_ip=$2::inet)`, leaseID, publicIP).Scan(&retained); err != nil || !retained {
		t.Fatal("incomplete cleanup lost lease evidence or exclusive claims")
	}
	f.exec("UPDATE panel.exit_lease_cleanups SET forwards_closed=true WHERE lease_id=$1 AND side='exit'", leaseID)
	released, err := store.Release(f.ctx, exitrights.LeaseAction{
		LeaseID: leaseIDText, OperationKey: operationKey, Version: quarantined.Version, Now: quarantined.QuarantineUntil,
	})
	if err != nil || released.Version != quarantined.Version+1 || released.State != exitrights.LeaseReleased {
		t.Fatal("release at the exact quarantine boundary failed")
	}
	read(leaseVersion+2, string(exitrights.LeaseReleased))

	assertProductAccessScopes(t, f, x, map[uuid.UUID][]uuid.UUID{
		x.userA: {x.bindingB}, x.userB: {x.bindingB},
	})
	for _, user := range []uuid.UUID{x.userA, x.userB} {
		var token string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", user).Scan(&token); err != nil || token == "" {
			t.Fatal("read post-release synthetic subscription token")
		}
		awaitRawSubscription(t, f, token, func(raw string) bool {
			return dedicatedWireScope(raw, user, false)
		})
	}
}
