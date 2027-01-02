package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type inventoryAgent struct {
	*testTransport
	read func(uuid.UUID) (wire.NativeGREInventory, error)
}

func (a inventoryAgent) ReadInventory(_ context.Context, id uuid.UUID) (wire.NativeGREInventory, error) {
	return a.read(id)
}

func TestNativeGREInventoryWindow(t *testing.T) {
	f := newFixture(t)
	snapshot := func(e wire.NativeGREEnd) wire.NativeGREInventory {
		return wire.NativeGREInventory{Schema: 1, NodeID: e.NodeID, Generation: e.Generation, NativeGREv1: true, ObservedAt: f.now, Revision: "2",
			Resources: wire.NativeGRELocalResources{NodeID: e.NodeID, Tunnels: []wire.NativeGRETunnelClaim{}, Addresses: []netip.Addr{e.Outer}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}}
	}
	entry, exit := snapshot(f.plan.Entry), snapshot(f.plan.Exit)
	exit.Resources.AssignedSNAT = []netip.Addr{f.plan.Policies[0].SNAT}
	now := f.now
	calls := 0
	var unavailable bool
	agent := inventoryAgent{testTransport: f.transport, read: func(id uuid.UUID) (wire.NativeGREInventory, error) {
		calls++
		if id == entry.NodeID {
			return entry, nil
		}
		if id != exit.NodeID {
			t.Fatal("unexpected inventory target")
		}
		if unavailable {
			return wire.NativeGREInventory{}, context.DeadlineExceeded
		}
		return exit, nil
	}}
	var w InventoryWindow
	pair := f.admission.Pair
	check := func(want error) {
		t.Helper()
		prior := w
		got, err := w.Inspect(t.Context(), agent, pair, f.plan, func() time.Time { return now })
		if !errors.Is(err, want) {
			t.Fatalf("inspect got %v want %v", err, want)
		}
		if want != nil {
			if got.Pair.ID != uuid.Nil || got.Resources != nil || w != prior {
				t.Fatal("published partial admission or advanced revision")
			}
		} else if got.Pair != pair || got.Entry != f.admission.Entry || got.Exit != f.admission.Exit || len(got.Resources) != 2 || f.plan.Validate(pair, got.Resources, now) != nil {
			t.Fatal("wrong endpoints or resources")
		}
	}
	pair.Approved = false
	check(wire.ErrNativeGREInvalid)
	pair = f.admission.Pair
	pair.Entry, pair.Exit = pair.Exit, pair.Entry
	check(wire.ErrNativeGREInvalid)
	if calls != 0 {
		t.Fatal("unapproved direction contacted agent")
	}
	pair = f.admission.Pair
	check(nil)
	check(nil)
	if calls != 4 {
		t.Fatal("both endpoints must be reread")
	}
	entry.Revision = "1"
	check(ErrStaleRevision)
	entry.Revision = "2"
	entry.Resources.Tables = []uint32{800}
	check(ErrStaleRevision)
	entry.Revision = "3"
	unavailable = true
	check(context.DeadlineExceeded)
	unavailable = false
	exit.Generation = uuid.New()
	check(wire.ErrNativeGREUnready)
	exit.Generation = f.plan.Exit.Generation
	exit.NativeGREv1 = false
	check(wire.ErrNativeGREUnready)
	exit.NativeGREv1 = true
	exit.Revision = "4"
	now = now.Add(wire.NativeGREInventoryMaxAge)
	exit.ObservedAt = now
	check(wire.ErrNativeGREUnready)
	entry.ObservedAt = now
	check(nil)
	assertCalls(t, f)
}

func TestNativeGREInventoryAfterPrepare(t *testing.T) {
	f := newFixture(t)
	digest, err := f.plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	state := "initial"
	f.transport.hook = func(call string) error {
		if call == "prepare exit" {
			state = "owned"
		}
		return nil
	}
	agent := inventoryAgent{testTransport: f.transport, read: func(id uuid.UUID) (wire.NativeGREInventory, error) {
		e := f.plan.Entry
		if id == f.plan.Exit.NodeID {
			e = f.plan.Exit
		}
		resources := wire.NativeGRELocalResources{NodeID: id, Tunnels: []wire.NativeGRETunnelClaim{}, Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}
		s := wire.NativeGREInventory{Schema: 1, NodeID: id, Generation: e.Generation, NativeGREv1: true, ObservedAt: f.now, Revision: "1", Resources: resources}
		record := Record{Plan: f.plan, PlanSHA256: digest}
		if id != f.plan.Exit.NodeID {
			if f.transport.active[record.fence(Entry)] {
				s.Revision = "2"
				s.Managed = []wire.NativeGREManagedClaim{record.liveTestClaim(Entry)}
			}
			return s, nil
		}
		s.Resources.AssignedSNAT = []netip.Addr{f.plan.Policies[0].SNAT}
		if state != "initial" {
			s.Revision = "2"
			resources.Tables = []uint32{f.plan.Policies[0].ExitTable}
			resources.Tunnels = []wire.NativeGRETunnelClaim{{LocalOuter: e.Outer, RemoteOuter: f.plan.Entry.Outer, Key: f.plan.Key}}
			c := wire.NativeGREManagedClaim{LinkID: f.plan.LinkID, AttemptID: f.plan.AttemptID, Revision: f.plan.Revision, PlanSHA256: digest, Resources: resources}
			if f.transport.active[record.fence(Exit)] {
				s.Revision = "3"
				c = record.liveTestClaim(Exit)
			}
			switch state {
			case "foreign":
				c.AttemptID = uuid.New()
			case "unexpected":
				c.Resources.Tables = []uint32{9090}
			case "overlap":
				s.Resources.Tables = resources.Tables
			}
			s.Managed = []wire.NativeGREManagedClaim{c}
		}
		return s, nil
	}}
	apply := func() error {
		var w InventoryWindow
		now := func() time.Time { return f.now }
		coordinator := New(f.s, agent, func(ctx context.Context, p wire.NativeGREPlan) (Admission, error) {
			return w.Inspect(ctx, agent, f.admission.Pair, p, now)
		}, now)
		_, err := coordinator.Apply(t.Context(), f.plan)
		return err
	}
	if err := apply(); err != nil || state != "owned" {
		t.Fatalf("activation after prepare: %v", err)
	}
	if err := apply(); err != nil {
		t.Fatalf("active replay: %v", err)
	}
	for _, variant := range []string{"foreign", "unexpected", "overlap"} {
		state = variant
		var w InventoryWindow
		a, err := w.Inspect(t.Context(), agent, f.admission.Pair, f.plan, func() time.Time { return f.now })
		if err == nil {
			err = f.plan.Validate(a.Pair, a.Resources, f.now)
		}
		if !errors.Is(err, wire.ErrNativeGREConflict) {
			t.Fatalf("accepted conflicting %s claim: %v", variant, err)
		}
	}
	if err := apply(); !errors.Is(err, wire.ErrNativeGREConflict) || len(f.transport.active) != 0 {
		t.Fatal("ambiguous ownership still active")
	}
}

func TestNativeGREInventoryReplacement(t *testing.T) {
	for _, variant := range []string{"closed", "foreign", "lingering"} {
		f := newFixture(t)
		old, err := f.c.Apply(t.Context(), f.plan)
		if err != nil {
			t.Fatal(err)
		}
		next := f.plan
		next.Revision = "2"
		next.AttemptID = uuid.New()
		prior := len(f.transport.calls)
		released := false
		f.transport.hook = func(call string) error {
			if call == "revoke exit" {
				released = true
			}
			return nil
		}
		other := uuid.New()
		newDigest, err := next.Digest()
		if err != nil {
			t.Fatal(err)
		}
		replacement := Record{Plan: next, PlanSHA256: newDigest}
		agent := inventoryAgent{testTransport: f.transport, read: func(id uuid.UUID) (wire.NativeGREInventory, error) {
			end := f.plan.Entry
			if id == f.plan.Exit.NodeID {
				end = f.plan.Exit
			}
			resources := wire.NativeGRELocalResources{NodeID: id, Tunnels: []wire.NativeGRETunnelClaim{}, Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}
			s := wire.NativeGREInventory{Schema: 1, NodeID: id, Generation: end.Generation, NativeGREv1: true, ObservedAt: f.now, Revision: "1", Resources: resources}
			side := Entry
			if id == f.plan.Exit.NodeID {
				side = Exit
				s.Resources.AssignedSNAT = []netip.Addr{f.plan.Policies[0].SNAT}
			} else if !released || variant == "lingering" {
				resources.Tables = []uint32{f.plan.Policies[0].EntryTable}
				resources.Addresses = []netip.Addr{end.Inner.Addr()}
				c := wire.NativeGREManagedClaim{LinkID: old.LinkID, AttemptID: old.AttemptID, Revision: old.Revision, PlanSHA256: old.PlanSHA256, Resources: resources}
				if variant == "foreign" {
					c.AttemptID = other
				}
				s.Managed = []wire.NativeGREManagedClaim{c}
			} else {
				s.Revision = "2"
			}
			if f.transport.active[replacement.fence(side)] {
				s.Revision = "3"
				s.Managed = []wire.NativeGREManagedClaim{replacement.liveTestClaim(side)}
			}
			return s, nil
		}}
		var window InventoryWindow
		now := func() time.Time { return f.now }
		coord := New(f.s, agent, func(ctx context.Context, p wire.NativeGREPlan) (Admission, error) {
			return window.Inspect(ctx, agent, f.admission.Pair, p, now)
		}, now)
		res, err := coord.ApplyAfter(t.Context(), next, old)
		calls := f.transport.calls[prior:]
		switch variant {
		case "foreign":
			if !errors.Is(err, wire.ErrNativeGREConflict) || len(calls) != 0 {
				t.Fatalf("foreign claim changed old route: %v", err)
			}
		case "lingering":
			if !errors.Is(err, wire.ErrNativeGREConflict) || !slices.Equal(calls, []string{"revoke entry", "revoke exit"}) {
				t.Fatalf("old claim survived both withdrawals: %v %v", err, calls)
			}
		case "closed":
			if err != nil || res.Revision != "2" || len(calls) < 3 || !slices.Equal(calls[:3], []string{"revoke entry", "revoke exit", "prepare exit"}) {
				t.Fatalf("valid replacement: %v %v", err, calls)
			}
		}
	}
}
