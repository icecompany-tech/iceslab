package nativegre

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

type recordedKernel struct {
	*recoveryKernel
	attempts []NetlinkPlan
	fail     bool
}

func (k *recordedKernel) RemoveProjection(_ context.Context, p NetlinkPlan) error {
	k.events = append(k.events, "projection")
	k.attempts = append(k.attempts, cloneRPDBPlan(p))
	if k.fail {
		return errFixtureFailure
	}
	return nil
}

func TestProjectionSurvivesRestartAndFailedRemoval(t *testing.T) {
	f, id, endpoint, k := journalFixture()
	path := initializeTestJournal(t, id)
	ctx := t.Context()
	runtime, err := OpenRecoveredExecutor(ctx, endpoint, k, k, path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	e := runtime.Executor
	e.now = func() time.Time { return f.now }
	e.after = func(time.Duration, func()) {}
	owner, err := e.preparePlan(ctx, f.plan, f.pair, f.entry.Claims)
	if err != nil {
		t.Fatal(err)
	}
	record := loadTestRecord(t, runtime.journal, owner.Slot)
	plan, err := record.decodeProjection()
	if err != nil || record.Phase != Prepared || !reflect.DeepEqual(plan, k.drawing) {
		t.Fatal("prepared record lost exact local plan")
	}
	// Even when a backend echoes a changed uplink, an otherwise identical
	// prepare must not silently adopt a different local projection.
	k.observed.Egress.Interface++
	for i := range k.drawing.Rules {
		k.drawing.Rules[i].Ingress.Interface++
	}
	if _, err = e.preparePlan(ctx, f.plan, f.pair, f.entry.Claims); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("local projection drift accepted: %v", err)
	}
	if err = runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	endpoint.Generation = testID(110)
	_, _, _, fresh := journalFixture()
	backend := &recordedKernel{recoveryKernel: fresh, fail: true}
	if next, err := OpenRecoveredExecutor(ctx, endpoint, backend, backend, path, id); next != nil || !errors.Is(err, errFixtureFailure) {
		t.Fatal("failed cleanup admitted")
	}
	if !slices.Equal(backend.events, []string{"startup-fence", "close", "projection"}) || len(backend.attempts) != 1 || !reflect.DeepEqual(backend.attempts[0], plan) {
		t.Fatal("cleanup changed target or used owner-only fallback")
	}
	backend.events = nil
	backend.fail = false
	recovered, err := OpenRecoveredExecutor(ctx, endpoint, backend, backend, path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recovered.Close(context.Background()) }()
	got := loadTestRecord(t, recovered.journal, owner.Slot)
	if got.Phase != Closed || got.Owner != owner || got.Projection != "" || !slices.Equal(backend.events, []string{"startup-fence", "close", "projection"}) || len(backend.attempts) != 2 || !reflect.DeepEqual(backend.attempts[1], plan) {
		t.Fatal("retry did not close the original effect")
	}
	if err = recovered.Executor.Recover(ctx, owner.Slot); err != nil || len(backend.attempts) != 2 {
		t.Fatal("repeated deletion")
	}
}

func TestRetainedClaimRequiresClosedJournal(t *testing.T) {
	now := time.Now().UTC()
	c, j, r, s := inventoryOwnerFixture(t, &now)
	s.Retained, s.Managed = s.Managed, nil
	for _, phase := range []Phase{Prepared, Active, Closing, Closed} {
		r.Phase = phase
		r.ValidUntil = now.Add(-time.Second)
		j.records[r.Owner.Slot] = r
		if err := c.CheckInventoryOwners(t.Context(), s); (err == nil) != (phase == Closed) {
			t.Fatalf("phase %d: %v", phase, err)
		}
	}
	s.Retained[0].AttemptID = testID(99)
	if err := c.CheckInventoryOwners(t.Context(), s); !errors.Is(err, ErrNativeGREUnready) {
		t.Fatal("retained claim from another attempt accepted")
	}
}
