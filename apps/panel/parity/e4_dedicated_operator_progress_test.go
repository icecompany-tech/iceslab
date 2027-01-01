package parity_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

func checkDedicatedOperatorProgress(t *testing.T, f productAccessOperator, assignmentID uuid.UUID) {
	t.Helper()
	var productID, userID, leaseID uuid.UUID
	var assignmentLeaseVersion int64
	if err := f.pool.QueryRow(f.ctx, `SELECT product_id,user_id,lease_id,lease_version
FROM panel.product_access_assignments WHERE id=$1`, assignmentID).Scan(&productID, &userID, &leaseID, &assignmentLeaseVersion); err != nil {
		t.Fatal("read dedicated operator assignment lease")
	}
	if leaseID == uuid.Nil || assignmentLeaseVersion <= 0 {
		t.Fatal("dedicated operator assignment has no lease")
	}

	var operationKey, leaseIDText, leaseState, leaseUser, leaseProduct, leaseScope, publicIP string
	var leaseVersion int64
	if err := f.pool.QueryRow(f.ctx, `SELECT id::text,operation_key,version,state,user_id,product,resource_scope,host(public_ip)
FROM panel.exit_leases WHERE id=$1`, leaseID).Scan(&leaseIDText, &operationKey, &leaseVersion, &leaseState, &leaseUser, &leaseProduct, &leaseScope, &publicIP); err != nil {
		t.Fatal("read dedicated operator lease")
	}
	if leaseIDText != leaseID.String() || leaseUser != userID.String() || leaseProduct != productID.String() || leaseScope != string(exitrights.ScopeDedicated) || leaseState != string(exitrights.LeaseReserved) || assignmentLeaseVersion != leaseVersion {
		t.Fatal("dedicated operator lease linkage is not exact")
	}

	applied, err := exitrights.NewStore(f.pool).Apply(f.ctx, exitrights.ApplyReceipt{
		LeaseID: leaseID.String(), OperationKey: operationKey, Version: uint64(leaseVersion),
		Side: exitrights.LeaseSideEntry, PublicIP: publicIP,
	}, time.Now().UTC())
	if err != nil {
		t.Fatal("apply dedicated operator entry receipt")
	}
	if applied.Version != uint64(leaseVersion) || applied.State != exitrights.LeaseApplying {
		t.Fatal("dedicated operator apply did not advance the lease to applying")
	}
	if _, ok := applied.Applied[exitrights.LeaseSideEntry]; !ok {
		t.Fatal("dedicated operator apply did not retain the entry receipt")
	}

	path := "/api/product-access/assignments/" + assignmentID.String() + "/dedicated-node"
	status, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read applying dedicated operator state: HTTP %d (%s)", status, responseError(body))
	}
	assertDedicatedOperatorRead(t, body, 2, 1, "applying")

	// Expiry advances the lease independently of the assignment. An
	// operator who had already loaded the assignment must still be able
	// to confirm the withdrawal, without releasing the claim twice.
	// Move only the fixture's deadline close to the server clock. The
	// expiry sweep gets neither a clock argument nor a lease ID.
	var waitUntil time.Time
	if err := f.pool.QueryRow(f.ctx, `UPDATE panel.exit_leases SET expires_at=clock_timestamp()+interval '1500 milliseconds'
 WHERE id=$1 AND version=$2 AND state='applying' RETURNING expires_at`, leaseID, leaseVersion).Scan(&waitUntil); err != nil {
		t.Fatal("set dedicated expiry fixture deadline")
	}
	if _, err := f.pool.Exec(f.ctx, `SELECT pg_sleep(greatest(0, extract(epoch from ($1::timestamptz-clock_timestamp()))::float8))`, waitUntil); err != nil {
		t.Fatal("wait for dedicated expiry")
	}
	awaitDedicatedExpiryJob(t, f, leaseID)
	status, body = f.request(t, true, http.MethodGet, path, nil, f.origin)
	if status != http.StatusOK {
		t.Fatal("read expired dedicated operator state")
	}
	assertDedicatedOperatorRead(t, body, 2, 2, "withdrawing")
}

// Run only the production expiry queue against the operator's own DB.
// Full scheduler registration is separately tested in the app package.
// In particular, a health poll must not change this scenario's inventory.
func awaitDedicatedExpiryJob(t *testing.T, f productAccessOperator, leaseID uuid.UUID) {
	t.Helper()
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	periodic := app.RegisterDedicatedExpiryWorker(f.pool, workers, queues)
	client, err := river.NewClient(riverpgxv5.New(f.pool), &river.Config{
		Schema: schema.StandSchedulerSchema, Logger: slog.New(slog.DiscardHandler),
		Workers: workers, Queues: queues, PeriodicJobs: []*river.PeriodicJob{periodic},
	})
	if err != nil || client.Start(f.ctx) != nil {
		t.Fatal("start dedicated expiry queue")
	}
	defer func() {
		drain, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := client.StopAndCancel(drain); err != nil {
			t.Error("stop dedicated expiry queue")
		}
	}()
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		var ran, failed, withdrawn bool
		err := f.pool.QueryRow(ctx, `SELECT
   EXISTS(SELECT FROM panel_scheduler.river_job WHERE kind='dedicated_lease_expire' AND state='completed' AND attempt=1),
   EXISTS(SELECT FROM panel_scheduler.river_job WHERE kind='dedicated_lease_expire' AND state IN ('discarded','cancelled','retryable')),
   EXISTS(SELECT FROM panel.exit_leases l WHERE l.id=$1 AND l.state='withdrawing' AND l.version=2
    AND l.updated_at>=l.expires_at AND l.quarantine_until IS NULL
    AND EXISTS (SELECT FROM panel.exit_lease_node_locks k WHERE k.lease_id=l.id AND k.dedicated)
    AND EXISTS (SELECT FROM panel.exit_lease_address_claims c WHERE c.lease_id=l.id AND c.public_ip=l.public_ip)
    AND NOT EXISTS (SELECT FROM panel.exit_lease_cleanups s WHERE s.lease_id=l.id))`, leaseID).Scan(&ran, &failed, &withdrawn)
		if err != nil || failed {
			t.Fatal("dedicated expiry job failed")
		}
		if ran && withdrawn {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("dedicated expiry job did not preserve the withdrawing lease")
		case <-tick.C:
		}
	}
}

func assertDedicatedWithdrawnRevision(t *testing.T, f productAccessOperator, assignmentID uuid.UUID) {
	t.Helper()
	var leaseID uuid.UUID
	var assignmentLeaseVersion int64
	if err := f.pool.QueryRow(f.ctx, `SELECT lease_id,lease_version
FROM panel.product_access_assignments WHERE id=$1`, assignmentID).Scan(&leaseID, &assignmentLeaseVersion); err != nil {
		t.Fatal("read withdrawn dedicated assignment")
	}
	var leaseVersion int64
	var state string
	var cleanups int
	if err := f.pool.QueryRow(f.ctx, `SELECT l.version,l.state,
 (SELECT count(*) FROM panel.exit_lease_cleanups c WHERE c.lease_id=l.id AND c.side IN ('entry','exit'))
FROM panel.exit_leases l WHERE l.id=$1`, leaseID).Scan(&leaseVersion, &state, &cleanups); err != nil {
		t.Fatal("read withdrawn dedicated lease")
	}
	if assignmentLeaseVersion != leaseVersion || state != string(exitrights.LeaseWithdrawing) || cleanups != 0 {
		t.Fatal("withdrawn dedicated assignment revision or cleanup state is wrong")
	}
}
