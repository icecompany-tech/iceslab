package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGREActiveRequiresBothPermits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		side   int
		want   error
		change func(*wire.NativeGREInventory)
	}{
		{"missing_entry", 0, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) { s.Managed = nil }},
		{"missing_exit", 1, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) { s.Managed = nil }},
		{"prepared_only", 0, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) { s.Managed[0].ActiveUntil = nil }},
		{"wrong_deadline", 1, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) {
			until := s.Managed[0].ActiveUntil.Add(-time.Second)
			s.Managed[0].ActiveUntil = &until
		}},
		{"foreign_attempt", 0, wire.ErrNativeGREConflict, func(s *wire.NativeGREInventory) { s.Managed[0].AttemptID = uuid.New() }},
		{"wrong_revision", 1, wire.ErrNativeGREConflict, func(s *wire.NativeGREInventory) { s.Managed[0].Revision = "2" }},
		{"wrong_digest", 0, wire.ErrNativeGREConflict, func(s *wire.NativeGREInventory) {
			s.Managed[0].PlanSHA256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		}},
		{"before_corresponding_probe", 0, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) {
			s.ObservedAt = s.ObservedAt.Add(-time.Millisecond)
		}},
		{"stale_snapshot", 1, wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) {
			s.ObservedAt = s.ObservedAt.Add(-wire.NativeGREInventoryMaxAge)
		}},
	} {
		for _, phase := range []string{"first", "after_save", "replay"} {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				f := newFixture(t)
				f.plan.ValidUntil = f.plan.ValidUntil.Add(-100 * time.Millisecond)
				fail := phase == "first"
				c := coordinatorWithInventory(f, func(i int, s *wire.NativeGREInventory) {
					if fail && i == tc.side && len(f.transport.active) == 2 {
						tc.change(s)
					}
				})
				if phase == "replay" {
					if got, err := c.Apply(t.Context(), f.plan); err != nil || got == (Result{}) {
						t.Fatalf("initial activation with both live permits: %+v, %v", got, err)
					}
					fail = true
				}
				savedActive := false
				f.s.fail = func(r Record) error {
					if r.Status == Active {
						savedActive = true
						if phase == "after_save" {
							fail = true
						}
					}
					return nil
				}
				got, err := c.Apply(t.Context(), f.plan)
				if !errors.Is(err, tc.want) || got != (Result{}) || f.s.record.Status != Revoked ||
					!f.s.record.EntryRevoked || !f.s.record.ExitRevoked || len(f.transport.active) != 0 ||
					f.s.record.EntryProbe.Revision != "" || f.s.record.ExitProbe.Revision != "" ||
					savedActive != (phase == "after_save") {
					t.Fatalf("missing exact permit survived: result=%+v status=%v saved=%t err=%v",
						got, f.s.record.Status, savedActive, err)
				}
				assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry",
					"commit exit", "commit entry", "revoke entry", "revoke exit")
			})
		}
	}
}

func TestNativeGREActiveRequiresExitPermitBeforeEntryCommit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		want   error
		change func(*wire.NativeGREInventory)
	}{
		{"lost_exit_permit", wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) { s.Managed = nil }},
		{"prepared_exit", wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) { s.Managed[0].ActiveUntil = nil }},
		{"stale_exit", wire.ErrNativeGREUnready, func(s *wire.NativeGREInventory) {
			s.ObservedAt = s.ObservedAt.Add(-wire.NativeGREInventoryMaxAge)
		}},
		{"foreign_exit_attempt", wire.ErrNativeGREConflict, func(s *wire.NativeGREInventory) {
			s.Managed[0].AttemptID = uuid.New()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			observed := false
			c := coordinatorWithInventory(f, func(i int, s *wire.NativeGREInventory) {
				if i == 1 && len(f.transport.active) == 1 {
					if len(s.Managed) != 1 || s.Managed[0].ActiveUntil == nil {
						t.Fatal("fixture did not observe an active exit")
					}
					observed = true
					tc.change(s)
				}
			})
			got, err := c.Apply(t.Context(), f.plan)
			if !observed || got != (Result{}) || !errors.Is(err, tc.want) ||
				f.s.record.Status != Revoked || !f.s.record.EntryRevoked || !f.s.record.ExitRevoked ||
				len(f.transport.active) != 0 || len(f.transport.prepared) != 0 {
				t.Fatalf("exit permit loss escaped cleanup: result=%+v status=%s err=%v", got, f.s.record.Status, err)
			}
			assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry",
				"commit exit", "revoke entry", "revoke exit")
		})
	}
}

func TestNativeGREActiveRejectsMissingSnapshots(t *testing.T) {
	for _, phase := range []string{"first", "replay"} {
		t.Run(phase, func(t *testing.T) {
			f := newFixture(t)
			if phase == "replay" {
				if _, err := coordinatorWithInventory(f, nil).Apply(t.Context(), f.plan); err != nil {
					t.Fatal(err)
				}
			}
			f.c.inspect = func(context.Context, wire.NativeGREPlan) (Admission, error) {
				return f.admission, nil
			}
			if got, err := f.c.Apply(t.Context(), f.plan); got != (Result{}) || !errors.Is(err, wire.ErrNativeGREUnready) ||
				f.s.record.Status != Revoked || !f.s.record.EntryRevoked || !f.s.record.ExitRevoked {
				t.Fatalf("snapshot-free result %+v, status=%s err=%v", got, f.s.record.Status, err)
			}
			want := []string{"prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit"}
			if phase == "replay" {
				want = append(want, "commit entry")
			}
			assertCalls(t, f, append(want, "revoke entry", "revoke exit")...)
		})
	}
}

func TestNativeGREActiveExpiresAtKernelCutoff(t *testing.T) {
	f := newFixture(t)
	f.plan.ValidUntil = f.plan.ValidUntil.Add(-100 * time.Millisecond)
	c := coordinatorWithInventory(f, nil)
	if _, err := c.Apply(t.Context(), f.plan); err != nil {
		t.Fatal(err)
	}
	f.now = f.plan.ValidUntil.Truncate(time.Second).Add(-501 * time.Millisecond)
	if _, err := c.Apply(t.Context(), f.plan); err != nil {
		t.Fatalf("replay outside commit budget: %v", err)
	}
	f.now = f.now.Add(time.Millisecond)
	if got, err := c.Apply(t.Context(), f.plan); got != (Result{}) || !errors.Is(err, wire.ErrNativeGREUnready) ||
		f.s.record.Status != Revoked || len(f.transport.active) != 0 {
		t.Fatalf("expired kernel permit published: %+v, status=%s, err=%v", got, f.s.record.Status, err)
	}
}

func TestNativeGREActiveStaleApplyAfterPreservesCurrent(t *testing.T) {
	f := newFixture(t)
	previous, next := startRetainedReplacement(t, f)
	c := coordinatorWithInventory(f, nil)
	current, err := c.ApplyAfter(t.Context(), next, previous)
	if err != nil {
		t.Fatal(err)
	}
	prior := len(f.transport.calls)
	stale := next
	stale.Revision, stale.AttemptID = "3", uuid.New()
	if _, err := c.ApplyAfter(t.Context(), stale, previous); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("replacement using older receipt got %v", err)
	}
	if got, err := c.ApplyAfter(t.Context(), next, previous); err != nil || got != current ||
		f.s.record.Status != Active || len(f.transport.active) != 2 || len(f.transport.calls) != prior {
		t.Fatalf("stale request disturbed current attempt: %+v, err=%v", got, err)
	}
}

func coordinatorWithInventory(f *fixture, alter func(int, *wire.NativeGREInventory)) *Coordinator {
	return New(f.s, f.transport, func(ctx context.Context, plan wire.NativeGREPlan) (Admission, error) {
		observation, err := f.transport.observe(f.admission, plan, f.now)
		if err != nil {
			return Admission{}, err
		}
		agent := inventoryAgent{testTransport: f.transport, read: func(id uuid.UUID) (wire.NativeGREInventory, error) {
			i := 0
			if id == plan.Exit.NodeID {
				i = 1
			}
			s := observation.snapshots[i]
			if alter != nil {
				alter(i, &s)
			}
			return s, nil
		}}
		var window InventoryWindow
		return window.Inspect(ctx, agent, f.admission.Pair, plan, func() time.Time { return f.now })
	}, func() time.Time { return f.now })
}
