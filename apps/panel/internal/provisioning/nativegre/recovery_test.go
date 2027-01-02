package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type recoveryRevokeFunc func(context.Context, Fence) (Fence, error)

func (r recoveryRevokeFunc) Revoke(ctx context.Context, fence Fence) (Fence, error) {
	return r(ctx, fence)
}

func TestNativeGRERecoveryBudgetPreservesRetry(t *testing.T) {
	f := newFixture(t)
	r := postgresRecord(t, f.plan)
	r.Status = Applying
	j := &testJournal{record: r}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	calls := 0
	agent := recoveryRevokeFunc(func(c context.Context, fence Fence) (Fence, error) {
		calls++
		if deadline, ok := c.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Fatal("agent RPC lacks a bounded deadline")
		}
		if fence.Side != Entry {
			t.Fatal("exit called after budget cancellation")
		}
		cancel()
		return Fence{}, context.Canceled
	})
	if err := recoverJournal(ctx, j, f.plan.LinkID, func() time.Time { return f.now }, agent); !errors.Is(err, context.Canceled) ||
		j.record.Status != Revoking || calls != 1 {
		t.Fatalf("cancelled recovery: calls=%d status=%s err=%v", calls, j.record.Status, err)
	}
	if err := recoverJournal(t.Context(), j, f.plan.LinkID, func() time.Time { return f.now }, f.transport); err != nil || j.record.Status != Revoked {
		t.Fatalf("next sweep did not finish cleanup: %v", err)
	}
	assertCalls(t, f, "revoke entry", "revoke exit")
}

func TestNativeGRERecoveryRechecksLatestRecord(t *testing.T) {
	f := newFixture(t)
	r := postgresRecord(t, f.plan)
	r.Status = Active
	j := &testJournal{record: r}
	agent := recoveryRevokeFunc(func(_ context.Context, fence Fence) (Fence, error) {
		t.Fatal("unexpired active or mismatched record must not revoke")
		return fence, nil
	})
	if err := recoverJournal(t.Context(), j, f.plan.LinkID, func() time.Time { return f.now }, agent); err != nil || j.record.Status != Active {
		t.Fatalf("latest active revision: %v", err)
	}
	if err := recoverJournal(t.Context(), j, uuid.UUID{15: 99}, func() time.Time { return f.now }, agent); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("incorrect record identity: %v", err)
	}
}
