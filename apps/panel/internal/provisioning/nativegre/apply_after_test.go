package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The second writer must not displace a revision it has never observed,
// even if its own revision number is higher than the winner's.
func TestNativeGREApplyAfterOneWriter(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	first, err := f.c.ApplyAfter(ctx, f.plan, Result{})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, revision := range []string{"2", "3"} {
		next := f.plan
		next.AttemptID = uuid.New()
		next.Revision = revision
		go func() {
			<-start
			_, err := f.newCoordinator().ApplyAfter(ctx, next, first)
			done <- err
		}()
	}
	close(start)
	a, b := <-done, <-done
	wonOnce := a == nil && errors.Is(b, ErrStaleRevision) || b == nil && errors.Is(a, ErrStaleRevision)
	if !wonOnce ||
		f.s.record.Status != Active || len(f.transport.active) != 2 {
		t.Fatal("replacement did not serialize against the preceding receipt")
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry",
		"revoke entry", "revoke exit", "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
}

func TestNativeGREApplyAfterStaleOrDenied(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.c.ApplyAfter(ctx, f.plan, Result{Revision: "1"}); !errors.Is(err, ErrStaleRevision) {
		t.Fatal("phantom predecessor accepted")
	}
	first, err := f.c.ApplyAfter(ctx, f.plan, Result{})
	if err != nil {
		t.Fatal(err)
	}
	next := f.plan
	next.AttemptID = uuid.New()
	next.Revision = "2"
	for _, change := range []func(*Result){
		func(r *Result) { r.LinkID = uuid.New() },
		func(r *Result) { r.Revision = "2" },
		func(r *Result) { r.AttemptID = uuid.New() },
		func(r *Result) { r.PlanSHA256 = "" },
		func(r *Result) { r.ValidUntil = r.ValidUntil.Add(time.Nanosecond) },
	} {
		bad := first
		change(&bad)
		if _, err := f.c.ApplyAfter(ctx, next, bad); !errors.Is(err, ErrStaleRevision) {
			t.Fatal("foreign predecessor accepted")
		}
	}
	f.c.inspect = func(ctx context.Context, p wire.NativeGREPlan) (Admission, error) {
		a, err := f.inspect(ctx, p)
		if err != nil {
			return Admission{}, err
		}
		return a, ErrSupersededRequest
	}
	if _, err := f.c.ApplyAfter(ctx, f.plan, first); !errors.Is(err, ErrSupersededRequest) || f.s.record.Status != Active {
		t.Fatal("obsolete request removed a live route")
	}
	assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
	f.admission.Pair.Approved = false
	if _, err := f.c.ApplyAfter(ctx, f.plan, first); err == nil || f.s.record.Status != Revoked || len(f.transport.active) != 0 {
		t.Fatal("confirmed loss of permission left a live route")
	}
}
