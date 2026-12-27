package pathhealth

import (
	"errors"
	"testing"
	"time"
)

func TestEntryGroupDrainsSiblingAndNewPathsUntilExplicitReturn(t *testing.T) {
	a := newFixture(t, 2*time.Minute)
	group := a.engine.entry
	path := a.engine.path
	path.Network, path.Service = "second-client-asn", "different-service"
	policy := a.engine.policy
	policy.Points = []Point{
		{ID: "first", Network: "network-a", ControlID: "control-a"},
		{ID: "second", Network: "network-b", ControlID: "control-b"},
	}
	bEngine, err := group.NewPath(path, policy)
	if err != nil {
		t.Fatal(err)
	}
	b := fixture{engine: bEngine, now: a.now}
	foreign, err := NewEntryGroup("another-entry")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := foreign.NewPath(path, policy); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign entry engine accepted: %v", err)
	}
	otherPath := path
	otherPath.Entry = "another-entry"
	other, err := foreign.NewPath(otherPath, policy)
	if err != nil {
		t.Fatal(err)
	}

	for range 3 {
		a.apply(t, Tunnel, Unavailable, Unavailable)
	}
	if !a.engine.Snapshot(a.now).BlockNewAssignments || b.engine.Snapshot(a.now).BlockNewAssignments {
		t.Fatal("ordinary component failure escaped its path")
	}
	a.apply(t, EntryLoad, Degraded, Degraded)
	firstOverload := a.now
	if !b.engine.Snapshot(firstOverload).EntryDraining || !b.engine.Snapshot(firstOverload).BlockNewAssignments ||
		b.engine.Snapshot(firstOverload).Stages[EntryLoad].Verdict != Unknown {
		t.Fatal("shared drain did not reach the sibling or mixed their diagnostics")
	}
	freshPath := path
	freshPath.Exit = "new-exit"
	fresh, err := group.NewPath(freshPath, policy)
	if err != nil {
		t.Fatal(err)
	}
	if !fresh.Snapshot(firstOverload).BlockNewAssignments || other.Snapshot(firstOverload).BlockNewAssignments {
		t.Fatal("new sibling did not inherit drain or another entry was blocked")
	}

	a.now = firstOverload.Add(7 * time.Minute)
	a.apply(t, EntryLoad, Degraded, Degraded)
	latestOverload := a.now
	b.now = firstOverload.Add(cooldown)
	b.apply(t, Entry, Healthy, Healthy)
	for range 3 {
		b.apply(t, EntryLoad, Healthy, Healthy)
	}
	action := func() ManualDecision {
		return ManualDecision{Actor: "admin", Reason: "operator checked entry capacity", At: b.now}
	}
	if err := b.engine.ReturnEntry(action(), b.now); !errors.Is(err, ErrManualReturn) {
		t.Fatal("return incorrectly used the initial overload time")
	}

	b.now = latestOverload.Add(cooldown)
	if err := b.engine.ReturnEntry(action(), b.now); !errors.Is(err, ErrManualReturn) {
		t.Fatal("return used stale healthy evidence")
	}
	b.apply(t, Entry, Healthy, Healthy)
	b.apply(t, EntryLoad, Healthy, Healthy)
	if !b.engine.Snapshot(b.now).EntryDraining {
		t.Fatal("healthy evidence cleared a latch without an operator")
	}
	if err := b.engine.ReturnEntry(action(), b.now); err != nil {
		t.Fatal(err)
	}
	if d := b.engine.Snapshot(b.now); d.EntryDraining || d.BlockNewAssignments || d.LastManual != action() {
		t.Fatalf("sibling return: %+v", d)
	}
	if d := fresh.Snapshot(b.now); d.EntryDraining || d.BlockNewAssignments || d.LastManual != action() {
		t.Fatalf("new path did not receive shared return: %+v", d)
	}
	if d := a.engine.Snapshot(b.now); d.EntryDraining || !d.BlockNewAssignments || !d.Stages[Tunnel].Restricted || d.Stages[EntryLoad].Restricted {
		t.Fatal("return cleared an independent path restriction or left a stale group restriction")
	}

	// A late batch sampled before the operator return must not relatch.
	late := a.round(EntryLoad, Degraded, Degraded)
	if err := a.engine.Apply(late, b.now); err != nil {
		t.Fatal(err)
	}
	if b.engine.Snapshot(b.now).BlockNewAssignments {
		t.Fatal("late pre-return overload relatched the entry")
	}
	a.now = b.now
	a.apply(t, EntryLoad, Degraded, Degraded)
	if !b.engine.Snapshot(a.now).BlockNewAssignments || other.Snapshot(a.now).BlockNewAssignments {
		t.Fatal("fresh recurrence failed to drain exactly the same entry")
	}
}

func TestEntryGroupIgnoresOverloadEvidenceAtOrBeforeManualReturn(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Round, time.Time)
	}{
		{"delayed probes", func(r *Round, returnedAt time.Time) {
			for i := range r.Observations {
				r.Observations[i].ObservedAt = returnedAt.Add(-time.Second)
				r.Observations[i].Control.ObservedAt = returnedAt.Add(-time.Second)
			}
		}},
		{"one old control", func(r *Round, returnedAt time.Time) {
			r.Observations[0].Control.ObservedAt = returnedAt.Add(-time.Second)
		}},
		{"control exactly at return", func(r *Round, returnedAt time.Time) {
			r.Observations[0].Control.ObservedAt = returnedAt
		}},
		{"probe exactly at return", func(r *Round, returnedAt time.Time) {
			r.Observations[0].ObservedAt = returnedAt
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newFixture(t, 20*time.Minute)
			a.apply(t, EntryLoad, Degraded, Degraded)
			a.now = a.now.Add(cooldown)
			a.apply(t, Entry, Healthy, Healthy)
			a.apply(t, EntryLoad, Healthy, Healthy)
			returnedAt := a.now
			action := ManualDecision{Actor: "admin", Reason: "post-overload ingress and capacity verified", At: returnedAt}
			if err := a.engine.ReturnEntry(action, returnedAt); err != nil {
				t.Fatal(err)
			}

			path := a.engine.path
			path.Network = "sibling-network"
			policy := a.engine.policy
			policy.Points = []Point{a.engine.points["first"], a.engine.points["second"]}
			sibling, err := a.engine.entry.NewPath(path, policy)
			if err != nil {
				t.Fatal(err)
			}
			b := fixture{engine: sibling, now: returnedAt}
			delayed := b.round(EntryLoad, Degraded, Degraded)
			tc.edit(&delayed, returnedAt)
			if err := b.engine.Apply(delayed, b.now); err != nil {
				t.Fatal(err)
			}
			if a.engine.Snapshot(b.now).EntryDraining || b.engine.Snapshot(b.now).EntryDraining {
				t.Fatal("a late round relatched the shared entry without two post-return probes and controls")
			}
			b.apply(t, EntryLoad, Degraded, Degraded)
			if !a.engine.Snapshot(b.now).EntryDraining {
				t.Fatal("two fresh post-return observations did not confirm overload")
			}
		})
	}
}

func TestEntryGroupRejectsManualReturnWithPreOverloadEvidence(t *testing.T) {
	for _, stage := range []Stage{Entry, EntryLoad} {
		for _, controlBefore := range []bool{false, true} {
			a := newFixture(t, 20*time.Minute)
			a.apply(t, EntryLoad, Degraded, Degraded)
			overloadedAt := a.now
			// A sibling without local cursor history can still receive a
			// control collected before the shared overload.
			path := a.engine.path
			path.Network = "sibling-network"
			policy := a.engine.policy
			policy.Points = []Point{a.engine.points["first"], a.engine.points["second"]}
			sibling, err := a.engine.entry.NewPath(path, policy)
			if err != nil {
				t.Fatal(err)
			}
			b := fixture{engine: sibling, now: overloadedAt.Add(cooldown)}
			for _, s := range []Stage{Entry, EntryLoad} {
				round := b.round(s, Healthy, Healthy)
				if s == stage {
					if controlBefore {
						round.Observations[0].Control.ObservedAt = overloadedAt.Add(-time.Second)
					} else {
						round.Observations[0].ObservedAt = overloadedAt
					}
				}
				if err := b.engine.Apply(round, b.now); err != nil {
					t.Fatal(err)
				}
			}
			action := ManualDecision{Actor: "admin", Reason: "post-overload check", At: b.now}
			if err := b.engine.ReturnEntry(action, b.now); !errors.Is(err, ErrManualReturn) {
				t.Fatalf("manual return accepted pre-overload evidence, stage=%d control=%t: %v", stage, controlBefore, err)
			}
			if !a.engine.Snapshot(b.now).EntryDraining {
				t.Fatal("failed return changed the shared latch")
			}
			b.apply(t, stage, Healthy, Healthy)
			action.At = b.now
			if err := b.engine.ReturnEntry(action, b.now); err != nil {
				t.Fatalf("fresh ingress and load did not permit manual return: %v", err)
			}
		}
	}
}
