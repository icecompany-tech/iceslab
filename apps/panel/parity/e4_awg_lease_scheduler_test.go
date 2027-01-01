package parity_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Observe only owner calls. The scheduler process must use its own
// production transport and independently load the binding mode from PG.
func (a *observedAWGAgent) ReconcileAWGDeviceLease(ctx context.Context, id uuid.UUID, cmd wire.AWGDeviceLease) error {
	a.calls++
	if err := a.transport.ReconcileAWGDeviceLease(ctx, id, cmd); err != nil {
		return err
	}
	a.acks++
	a.last = cmd.Snapshot
	a.lastLease = cmd
	if len(cmd.Snapshot.Devices) == 0 {
		a.emptyAcks++
	}
	return nil
}

func (s ownerSimulator) leaseReceipt(t *testing.T, attempt int64, active bool) int64 {
	t.Helper()
	var expires, pending, n int64
	var valid bool
	err := s.f.pool.QueryRow(s.f.ctx, `SELECT lease_expires_at,lease_pending_until,lease_attempt,
	  leased AND CASE WHEN $3::boolean THEN phase='active' AND length(lease_digest)=64
	    AND lease_expires_at>extract(epoch FROM clock_timestamp())
	    AND lease_expires_at<=extract(epoch FROM clock_timestamp())+120
	  ELSE phase='withdrawn' AND lease_expires_at=0 AND lease_digest='' END
	  FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`,
		s.endpoint.Target.BindingID, s.ownerID, active).Scan(&expires, &pending, &n, &valid)
	if err != nil || !valid || pending != 0 || n != attempt {
		t.Fatalf("unconfirmed deadline at attempt %d", attempt)
	}
	return expires
}

func (s ownerSimulator) checkLeasedScheduler(t *testing.T, root string, a, b awgdevices.Device, check func(string, ...awgdevices.Device), link leaseTestLink) {
	probe := func(phase string, until int64, devices ...awgdevices.Device) {
		s.assertDevice(t, a, !slices.Contains(devices, a))
		s.assertDevice(t, b, !slices.Contains(devices, b) && !leaseOutage())
		check(phase, devices...)
		observed, err := os.ReadFile(filepath.Join(root, phase+".until"))
		if err != nil || string(observed) != strconv.FormatInt(until, 10) {
			t.Fatalf("panel and node deadline mismatch at %s", phase)
		}
		waitE4BridgeMarker(t, filepath.Join(root, phase+".probed"))
	}
	pair := s.receipt(t)
	if pair.revision != 2 || !pair.idle || len(pair.confirmed) != 2 ||
		!slices.Contains(pair.confirmed, a.DeviceID) || !slices.Contains(pair.confirmed, b.DeviceID) {
		t.Fatal("expected both devices before scheduled renewal")
	}
	before := s.leaseReceipt(t, 2, true)
	probe("lease-active", before, a, b)
	// Make a single active receipt immediately due. The scheduler itself
	// must claim and renew it, with the regular 20s cycle for both revokes.
	s.f.exec("UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1 AND owner_id=$2",
		s.endpoint.Target.BindingID, s.ownerID)
	s.watchAWGJobReceipts()
	var survivor awgDeliveryReceipt
	var cutoff, lastJob int64
	s.withScheduler(t, func() {
		ctx, cancel := context.WithTimeout(s.f.ctx, 45*time.Second)
		defer cancel()
		var job int64
		for job == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("no confirmed renewal job")
			case <-time.After(75 * time.Millisecond):
				job = s.removalJob(t, ctx, pair.revision, 0)
			}
		}
		renewed := s.receipt(t)
		end := s.leaseReceipt(t, 3, true)
		if end <= before || renewed.revision != pair.revision || renewed.digest != pair.digest || !renewed.idle || !slices.Equal(renewed.confirmed, pair.confirmed) {
			t.Fatal("renewal changed the roster or failed to advance cutoff")
		}
		probe("lease-renewed", end, a, b)
		s.revoke(t, a)
		reduced, second := s.awaitRemoval(t, renewed, b.DeviceID, job)
		if second <= job || s.leaseReceipt(t, 4, true) != end {
			t.Fatal("reduction silently renewed the surviving device")
		}
		probe("lease-reduced", end, b)
		if leaseOutage() {
			survivor, cutoff, lastJob = reduced, end, second
			return
		}
		s.revoke(t, b)
		_, third := s.awaitRemoval(t, reduced, uuid.Nil, second)
		if third <= second || s.leaseReceipt(t, 4, false) != 0 {
			t.Fatal("unconfirmed final withdrawal")
		}
		probe("lease-withdrawn", 0)
	})
	if leaseOutage() {
		s.checkLeaseOutage(t, link, survivor, cutoff, b, probe)
		// The owner has not revoked B. A restarted scheduler may only clean
		// up a timed out roster, never extend the expired permission.
		s.withScheduler(t, func() {
			_, job := s.awaitRemoval(t, survivor, uuid.Nil, lastJob)
			if job <= lastJob || s.leaseReceipt(t, 4, false) != 0 {
				t.Fatal("unconfirmed cleanup after expiry")
			}
			probe("lease-withdrawn", 0)
		})
	}
}
