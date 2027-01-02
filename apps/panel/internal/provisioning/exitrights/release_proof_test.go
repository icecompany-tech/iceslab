package exitrights

import (
	"errors"
	"testing"
	"time"
)

func TestLeaseReleaseRechecksCleanupProof(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	start := NewLeaseManager()
	l, err := start.Reserve(leaseTestInput("reloaded", "user", now))
	if err != nil {
		t.Fatal(err)
	}
	action := LeaseAction{LeaseID: l.ID, OperationKey: l.OperationKey, Version: l.Version}
	l, err = start.Revoke(action)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		now = now.Add(time.Second)
		l, err = start.Cleanup(CleanupReceipt{LeaseID: l.ID, OperationKey: l.OperationKey, Side: side,
			Version: l.Version, PublicIP: l.PublicIP, At: now, SessionsClosed: true, ForwardsClosed: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	action.Version = l.Version
	action.Now = l.QuarantineUntil
	invalid := func(name string, bad Lease) {
		t.Helper()
		restored := managerForLease(bad)
		if _, err := restored.Release(action); !errors.Is(err, ErrCleanupIncomplete) || restored.leases[l.ID].State != LeaseQuarantine {
			t.Errorf("accepted invalid release evidence: %s", name)
		}
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		for name, change := range map[string]func(*CleanupReceipt){
			"wrong version":      func(r *CleanupReceipt) { r.Version-- },
			"wrong lease":        func(r *CleanupReceipt) { r.LeaseID = "other" },
			"wrong operation":    func(r *CleanupReceipt) { r.OperationKey = "other" },
			"wrong side":         func(r *CleanupReceipt) { r.Side = LeaseSide("other") },
			"wrong IP":           func(r *CleanupReceipt) { r.PublicIP = "" },
			"sessions open":      func(r *CleanupReceipt) { r.SessionsClosed = false },
			"forwards open":      func(r *CleanupReceipt) { r.ForwardsClosed = false },
			"unknown time":       func(r *CleanupReceipt) { r.At = time.Time{} },
			"premature deadline": func(r *CleanupReceipt) { r.At = now.Add(time.Microsecond) },
		} {
			bad := cloneLease(l)
			receipt := bad.Cleaned[side]
			change(&receipt)
			bad.Cleaned[side] = receipt
			invalid(string(side)+" "+name, bad)
		}
	}
	for _, deadline := range []time.Time{{}, l.QuarantineUntil.Add(-time.Microsecond)} {
		bad := cloneLease(l)
		bad.QuarantineUntil = deadline
		invalid("shortened quarantine", bad)
	}
	// Simulate a PostgreSQL round-trip of a sub-microsecond duration.
	// Neither the persisted floor nor a premature caller clock suffices.
	fraction := cloneLease(l)
	fraction.quarantine += time.Nanosecond
	restored := managerForLease(fraction)
	if _, err := restored.Release(action); !errors.Is(err, ErrLeaseState) {
		t.Fatal("released at the truncated deadline")
	}
	later := action
	later.Now = later.Now.Add(time.Nanosecond)
	if _, err := restored.Release(later); err != nil {
		t.Fatal("full fractional interval was not honored")
	}
	released, err := managerForLease(l).Release(action)
	if err != nil || released.State != LeaseReleased {
		t.Fatal("complete proof rejected on quarantine boundary")
	}
}
