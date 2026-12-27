package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGRERetainedReplacement(t *testing.T) {
	for _, start := range []string{"active", "revoked"} {
		t.Run(start, func(t *testing.T) {
			f := newFixture(t)
			previous, next := startRetainedReplacement(t, f)
			if start == "revoked" {
				if err := f.c.Revoke(t.Context(), previous.LinkID, previous.Revision); err != nil {
					t.Fatal(err)
				}
			}
			coord := retainedReplacementCoordinator(f, previous, next, nil)
			result, err := coord.ApplyAfter(t.Context(), next, previous)
			if err != nil || result.Revision != next.Revision || f.s.record.Status != Active ||
				len(f.transport.active) != 2 || len(f.transport.prepared) != 2 {
				t.Fatalf("replacement did not activate both ends: result=%+v, status=%v, err=%v", result, f.s.record.Status, err)
			}
			for _, side := range []Side{Entry, Exit} {
				if !f.transport.active[f.s.record.fence(side)] {
					t.Fatalf("%s active receipt is not the replacement", side)
				}
			}
			want := []string{"prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry"}
			assertCalls(t, f, slices.Concat(want, []string{"revoke entry", "revoke exit"}, want)...)

			replay, err := coord.ApplyAfter(t.Context(), next, previous)
			if err != nil || replay != result {
				t.Fatalf("replacement replay got %+v, err=%v", replay, err)
			}
			assertCalls(t, f, slices.Concat(want, []string{"revoke entry", "revoke exit"}, want)...)
		})
	}
}

func TestNativeGRERetainedReplacementRejectsConflicts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*wire.NativeGREInventory)
	}{
		{"foreign_attempt", func(s *wire.NativeGREInventory) {
			s.Retained[0].AttemptID = uuid.New()
		}},
		{"wrong_revision", func(s *wire.NativeGREInventory) {
			s.Retained[0].Revision = "3"
		}},
		{"wrong_digest", func(s *wire.NativeGREInventory) {
			s.Retained[0].PlanSHA256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		}},
		{"wrong_resources", func(s *wire.NativeGREInventory) {
			s.Retained[0].Resources.Routes[0] = netip.MustParsePrefix("203.0.113.11/32")
		}},
		{"unpartitioned_duplicate", func(s *wire.NativeGREInventory) {
			s.Resources.SNAT = slices.Clone(s.Retained[0].Resources.SNAT)
		}},
		{"another_link", func(s *wire.NativeGREInventory) {
			other := s.Retained[0]
			other.LinkID = uuid.New()
			s.Retained = append(s.Retained, other)
		}},
		{"old_managed", func(s *wire.NativeGREInventory) {
			s.Managed, s.Retained = s.Retained, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			previous, next := startRetainedReplacement(t, f)
			if err := f.c.Revoke(t.Context(), previous.LinkID, previous.Revision); err != nil {
				t.Fatal(err)
			}
			prior := len(f.transport.calls)
			coord := retainedReplacementCoordinator(f, previous, next, func(s *wire.NativeGREInventory) {
				if s.NodeID == next.Exit.NodeID && len(s.Retained) > 0 {
					tc.change(s)
				}
			})
			_, err := coord.ApplyAfter(t.Context(), next, previous)
			if !errors.Is(err, wire.ErrNativeGREConflict) || f.s.record.Status != Revoked || len(f.transport.calls) != prior {
				t.Fatalf("conflicting replacement escaped preflight: status=%v calls=%v err=%v",
					f.s.record.Status, f.transport.calls[prior:], err)
			}
		})
	}
}

func TestNativeGRERetainedReplacementChecksLockedPredecessor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Record, *wire.NativeGREPlan)
	}{
		{"missing_revoke_ack", func(r *Record, _ *wire.NativeGREPlan) { r.ExitRevoked = false }},
		{"changed_generation", func(_ *Record, p *wire.NativeGREPlan) { p.Entry.Generation = uuid.New() }},
		{"changed_mtu", func(_ *Record, p *wire.NativeGREPlan) { p.MTU-- }},
		{"changed_key", func(_ *Record, p *wire.NativeGREPlan) { p.Key++ }},
		{"changed_source", func(_ *Record, p *wire.NativeGREPlan) { p.Policies[0].Source = netip.MustParsePrefix("10.52.0.11/32") }},
		{"changed_snat", func(_ *Record, p *wire.NativeGREPlan) { p.Policies[0].SNAT = netip.MustParseAddr("198.51.100.21") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			previous, next := startRetainedReplacement(t, f)
			if err := f.c.Revoke(t.Context(), previous.LinkID, previous.Revision); err != nil {
				t.Fatal(err)
			}
			tc.change(&f.s.record, &next)
			prior := len(f.transport.calls)
			coord := retainedReplacementCoordinator(f, previous, next, nil)
			_, err := coord.ApplyAfter(t.Context(), next, previous)
			if !errors.Is(err, wire.ErrNativeGREConflict) || len(f.transport.calls) != prior || f.s.record.Status != Revoked {
				t.Fatalf("ineligible predecessor exempted retained claims: status=%v calls=%v err=%v",
					f.s.record.Status, f.transport.calls[prior:], err)
			}
		})
	}
}

func TestNativeGRERetainedReplacementRequiresExplicitReceipt(t *testing.T) {
	f := newFixture(t)
	previous, next := startRetainedReplacement(t, f)
	if err := f.c.Revoke(t.Context(), previous.LinkID, previous.Revision); err != nil {
		t.Fatal(err)
	}
	prior := len(f.transport.calls)
	coord := retainedReplacementCoordinator(f, previous, next, nil)
	if _, err := coord.Apply(t.Context(), next); !errors.Is(err, wire.ErrNativeGREConflict) {
		t.Fatalf("implicit replacement got %v, want retained resource conflict", err)
	}
	stale := previous
	stale.AttemptID = uuid.New()
	if _, err := coord.ApplyAfter(t.Context(), next, stale); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("replacement with stale receipt got %v, want stale revision", err)
	}
	if f.s.record.Status != Revoked || len(f.transport.calls) != prior {
		t.Fatal("rejected replacement touched the agents or the revoked journal")
	}
}

func TestNativeGRERetainedReplacementRechecksBeforeAndAfterPrepare(t *testing.T) {
	for _, phase := range []string{"after_reserve", "after_prepare"} {
		t.Run(phase, func(t *testing.T) {
			f := newFixture(t)
			previous, next := startRetainedReplacement(t, f)
			if err := f.c.Revoke(t.Context(), previous.LinkID, previous.Revision); err != nil {
				t.Fatal(err)
			}
			prior := len(f.transport.calls)
			coord := retainedReplacementCoordinator(f, previous, next, func(s *wire.NativeGREInventory) {
				if s.NodeID != next.Exit.NodeID || f.s.record.Plan.Revision != next.Revision {
					return
				}
				switch phase {
				case "after_reserve":
					s.Resources.SNAT = []netip.Addr{next.Policies[0].SNAT}
				case "after_prepare":
					if len(s.Managed) != 0 {
						old := Record{Plan: f.plan, PlanSHA256: previous.PlanSHA256}
						s.Managed = nil
						s.Retained = []wire.NativeGREManagedClaim{retainedTestClaim(old, Exit)}
					}
				}
			})
			_, err := coord.ApplyAfter(t.Context(), next, previous)
			want := []string{"revoke entry", "revoke exit"}
			if phase == "after_prepare" {
				want = slices.Concat([]string{"prepare exit", "prepare entry", "probe exit", "probe entry"}, want)
			}
			if !errors.Is(err, wire.ErrNativeGREConflict) || !slices.Equal(f.transport.calls[prior:], want) ||
				f.s.record.Status != Revoked || len(f.transport.active) != 0 {
				t.Fatalf("conflict escaped %s: status=%v calls=%v err=%v", phase, f.s.record.Status, f.transport.calls[prior:], err)
			}
		})
	}
}

func startRetainedReplacement(t *testing.T, f *fixture) (Result, wire.NativeGREPlan) {
	t.Helper()
	previous, err := f.c.Apply(t.Context(), f.plan)
	if err != nil {
		t.Fatal(err)
	}
	next := f.plan
	next.AttemptID, next.Revision = uuid.New(), "2"
	next.Policies = slices.Clone(next.Policies)
	return previous, next
}

func retainedReplacementCoordinator(f *fixture, previous Result, next wire.NativeGREPlan, alter func(*wire.NativeGREInventory)) *Coordinator {
	old := Record{Plan: f.plan, PlanSHA256: previous.PlanSHA256}
	digest, _ := next.Digest() // The fixture uses typed, serializable plan fields.
	newRecord := Record{Plan: next, PlanSHA256: digest}
	var revision uint64
	agent := inventoryAgent{testTransport: f.transport, read: func(nodeID uuid.UUID) (wire.NativeGREInventory, error) {
		side, end := Entry, next.Entry
		if nodeID == next.Exit.NodeID {
			side, end = Exit, next.Exit
		}
		revision++
		s := wire.NativeGREInventory{
			Schema: wire.NativeGREInventorySchema, NodeID: nodeID, Generation: end.Generation,
			NativeGREv1: true, ObservedAt: f.now, Revision: strconv.FormatUint(revision, 10),
			Resources: wire.NativeGRELocalResources{
				NodeID: nodeID, Tunnels: []wire.NativeGRETunnelClaim{}, Addresses: []netip.Addr{},
				Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{}, SNAT: []netip.Addr{},
				AssignedSNAT: []netip.Addr{},
			},
		}
		if side == Exit {
			s.Resources.AssignedSNAT = []netip.Addr{f.plan.Policies[0].SNAT, netip.MustParseAddr("198.51.100.21")}
		}
		switch {
		case f.transport.active[newRecord.fence(side)]:
			s.Managed = []wire.NativeGREManagedClaim{newRecord.liveTestClaim(side)}
		case f.transport.prepared[newRecord.fence(side)]:
			resources := retainedTestClaim(newRecord, side)
			if side == Entry {
				resources.Resources.Routes = []netip.Prefix{}
			}
			s.Managed = []wire.NativeGREManagedClaim{resources}
		case f.transport.revoked[old.fence(side)]:
			s.Retained = []wire.NativeGREManagedClaim{retainedTestClaim(old, side)}
		default:
			resources := retainedTestClaim(old, side)
			if side == Entry {
				resources.Resources.Routes = []netip.Prefix{}
			}
			s.Managed = []wire.NativeGREManagedClaim{resources}
		}
		if alter != nil {
			alter(&s)
		}
		return s, nil
	}}
	var window InventoryWindow
	now := func() time.Time { return f.now }
	return New(f.s, agent, func(ctx context.Context, p wire.NativeGREPlan) (Admission, error) {
		return window.Inspect(ctx, agent, f.admission.Pair, p, now)
	}, now)
}

func retainedTestClaim(record Record, side Side) wire.NativeGREManagedClaim {
	p := record.Plan
	end, peer := p.Entry, p.Exit
	resources := wire.NativeGRELocalResources{
		Routes: []netip.Prefix{p.Policies[0].Source}, SNAT: []netip.Addr{},
		Tables: []uint32{}, Priorities: []uint32{}, AssignedSNAT: []netip.Addr{},
	}
	if side == Exit {
		end, peer = p.Exit, p.Entry
		resources.SNAT = []netip.Addr{p.Policies[0].SNAT}
	}
	resources.NodeID = end.NodeID
	resources.Tunnels = []wire.NativeGRETunnelClaim{{LocalOuter: end.Outer, RemoteOuter: peer.Outer, Key: p.Key}}
	resources.Addresses = []netip.Addr{end.Inner.Addr()}
	return wire.NativeGREManagedClaim{
		LinkID: p.LinkID, AttemptID: p.AttemptID, Revision: p.Revision,
		PlanSHA256: record.PlanSHA256, Resources: resources,
	}
}
