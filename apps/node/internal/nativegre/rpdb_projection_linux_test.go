package nativegre

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestRPDBRemoveRecordedRoutesUsesExactReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		side Side
	}{{"entry", EntrySide}, {"exit", ExitSide}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			backend, kernel, plan := rpdbFixture(t, tc.side)
			if err := backend.PrepareOwnedRoutes(ctx, plan, 92); err != nil {
				t.Fatal(err)
			}
			initialWrites, initialReads := len(kernel.writes), kernel.readCalls
			wrongOwner := plan
			wrongOwner.Owner.AttemptID = testID(61)
			if err := backend.RemoveRecordedRoutes(ctx, wrongOwner); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("wrong owner: %v", err)
			}
			wrongRoutes := cloneRPDBPlan(plan)
			wrongRoutes.Routes[0].Metric++
			if err := backend.RemoveRecordedRoutes(ctx, wrongRoutes); !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("wrong metric: %v", err)
			}
			wrongNode := plan
			wrongNode.Owner.NodeID = testID(62)
			if err := backend.RemoveRecordedRoutes(ctx, wrongNode); !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("wrong local node: %v", err)
			}
			wrongOrder := cloneRPDBPlan(plan)
			wrongOrder.Routes[0], wrongOrder.Routes[1] = wrongOrder.Routes[1], wrongOrder.Routes[0]
			if err := backend.RemoveRecordedRoutes(ctx, wrongOrder); !errors.Is(err, ErrNativeGREInvalid) {
				t.Fatalf("wrong route order: %v", err)
			}
			changedProjection := cloneRPDBPlan(plan)
			for i := range changedProjection.Rules {
				if !changedProjection.Rules[i].Ingress.Local {
					changedProjection.Rules[i].Ingress.Interface++
				}
			}
			if err := backend.RemoveRecordedRoutes(ctx, changedProjection); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("valid shape but different ingress: %v", err)
			}
			if kernel.readCalls != initialReads || len(kernel.writes) != initialWrites ||
				!slices.Equal(kernel.authority, []RPDBAction{RPDBPrepare}) {
				t.Fatal("an invalid recorded projection reached authority or the kernel")
			}
			unrelated := routeRPDBObject(Route{Table: 254, Kind: TunnelRoute, Destination: defaultIPv4}, 4)
			foreign := routeRPDBObject(Route{Table: plan.Rules[0].Table, Kind: UnreachableRoute, Destination: defaultIPv4, Metric: 77}, 0)
			kernel.objects[unrelated], kernel.objects[foreign] = struct{}{}, struct{}{}
			if err := backend.RemoveRecordedRoutes(ctx, plan); !errors.Is(err, ErrNativeGREConflict) || len(kernel.writes) != initialWrites {
				t.Fatalf("foreign object did not block acknowledged cleanup: %v", err)
			}
			delete(kernel.objects, foreign)
			if err := backend.RemoveRecordedRoutes(ctx, plan); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(kernel.authority, []RPDBAction{RPDBPrepare, RPDBRemove, RPDBRemove}) ||
				len(kernel.writes) != 2*initialWrites || len(backend.owned) != 0 || len(kernel.objects) != 1 {
				t.Fatal("cleanup did not use the remembered index and remove exactly its acknowledged scope")
			}
			if _, ok := kernel.objects[unrelated]; !ok {
				t.Fatal("cleanup removed the unrelated route")
			}
		})
	}
}

func TestRPDBRemoveRecordedRoutesProvesAbsence(t *testing.T) {
	for _, tc := range []struct {
		name        string
		want        error
		wantReads   int
		matching    bool
		object      func(NetlinkPlan) rpdbObject
		beforeLease func(*LinuxRPDB, NetlinkPlan) error
		nilRelease  bool
	}{
		{name: "empty scope with unrelated route", wantReads: 1, object: func(NetlinkPlan) rpdbObject {
			return routeRPDBObject(Route{Table: 254, Kind: TunnelRoute, Destination: defaultIPv4}, 4)
		}},
		{name: "identical unacknowledged objects after restart", matching: true, wantReads: 1, want: ErrNativeGREConflict},
		{name: "foreign route in reserved table", wantReads: 1, want: ErrNativeGREConflict, object: func(p NetlinkPlan) rpdbObject {
			return routeRPDBObject(Route{Table: p.Rules[0].Table, Kind: UnreachableRoute, Destination: defaultIPv4, Metric: 77}, 0)
		}},
		{name: "foreign rule at reserved priority", wantReads: 1, want: ErrNativeGREConflict, object: func(p NetlinkPlan) rpdbObject {
			r := p.Rules[0]
			r.Table = 5000
			return ruleRPDBObject(r, "foreign")
		}},
		{name: "authority denied", want: ErrNativeGREUnready, beforeLease: func(*LinuxRPDB, NetlinkPlan) error {
			return ErrNativeGREUnready
		}},
		{name: "nil authority lease", want: ErrNativeGREUnready, nilRelease: true},
		{name: "receipt appears during authority", want: ErrNativeGREConflict, beforeLease: func(b *LinuxRPDB, p NetlinkPlan) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.owned[p.Owner.Slot] = &rpdbClaim{plan: p, index: 92}
			return nil
		}},
		{name: "overlapping local reservation", want: ErrNativeGREConflict, beforeLease: func(b *LinuxRPDB, p NetlinkPlan) error {
			b.mu.Lock()
			defer b.mu.Unlock()
			other := p.Owner.Slot
			other.LinkID = testID(63)
			b.owned[other] = &rpdbClaim{scope: rpdbScope{priorities: map[uint32]bool{p.Rules[0].Priority: true}}}
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			old, kernel, plan := rpdbFixture(t, ExitSide)
			if tc.matching {
				if err := old.PrepareOwnedRoutes(ctx, plan, 92); err != nil {
					t.Fatal(err)
				}
			}
			if tc.object != nil {
				kernel.objects[tc.object(plan)] = struct{}{}
			}
			kernel.badTunnel = true // Absence must not try to verify an ifindex.
			local := old.local
			local.Generation = testID(64)
			var rebooted *LinuxRPDB
			var err error
			calls := 0
			rebooted, err = NewLinuxRPDB(local, old.id, func(_ context.Context, e Endpoint, id JournalIdentity, p NetlinkPlan, index int, action RPDBAction) (func(), error) {
				calls++
				if index != 0 || action != RPDBCheckAbsent || e != local || id != old.id ||
					!reflect.DeepEqual(p, plan) || kernel.held {
					t.Fatal("absence check did not request the exact scope with index zero")
				}
				if !rebooted.mu.TryLock() {
					t.Fatal("backend mutex was held while requesting authority")
				}
				rebooted.mu.Unlock()
				if tc.beforeLease != nil {
					if err := tc.beforeLease(rebooted, p); err != nil {
						return nil, err
					}
				}
				if tc.nilRelease {
					return nil, nil
				}
				kernel.held = true
				return func() { kernel.held = false }, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			rebooted.open = old.open
			writes, reads, lookups, objects := len(kernel.writes), kernel.readCalls, kernel.ingressCalls, len(kernel.objects)
			err = rebooted.RemoveRecordedRoutes(ctx, plan)
			if !errors.Is(err, tc.want) {
				t.Fatalf("absence result: got %v, want %v", err, tc.want)
			}
			if calls != 1 || kernel.held || len(kernel.writes) != writes || kernel.readCalls-reads != tc.wantReads ||
				kernel.ingressCalls != lookups || len(kernel.objects) != objects {
				t.Fatal("absence check changed kernel objects, resolved an interface or leaked authority")
			}
		})
	}
}
