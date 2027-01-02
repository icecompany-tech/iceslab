package nativegre

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGREInventoryRetainsForeignConflicts(t *testing.T) {
	f := newFixture(t)
	plan := f.plan
	digest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	policy := plan.Policies[0]
	otherSNAT := netip.MustParseAddr("203.0.113.40")
	otherPriority := policy.ExitPriority + 1

	for _, tc := range []struct {
		name            string
		foreignSNAT     int
		foreignPriority int
		wantErr         error
	}{
		{name: "managed_only"},
		{name: "foreign_snat", foreignSNAT: 1, wantErr: wire.ErrNativeGREConflict},
		{name: "foreign_priority", foreignPriority: 1, wantErr: wire.ErrNativeGREConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Give both input slices spare capacity so appending another claim
			// would overwrite their backing arrays if the projection reused them.
			snatStorage := []netip.Addr{policy.SNAT, netip.MustParseAddr("203.0.113.254")}
			priorityStorage := []uint32{policy.ExitPriority, policy.ExitPriority + 2}
			beforeSNAT, beforePriorities := slices.Clone(snatStorage), slices.Clone(priorityStorage)
			resources := wire.NativeGRELocalResources{
				NodeID: plan.Exit.NodeID, Tunnels: []wire.NativeGRETunnelClaim{},
				Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{},
				SNAT: snatStorage[:tc.foreignSNAT], Priorities: priorityStorage[:tc.foreignPriority],
				AssignedSNAT: []netip.Addr{policy.SNAT},
			}
			owned := resources
			owned.AssignedSNAT = []netip.Addr{}
			owned.SNAT = []netip.Addr{policy.SNAT}
			owned.Priorities = []uint32{policy.ExitPriority}
			claim := wire.NativeGREManagedClaim{
				LinkID: plan.LinkID, AttemptID: plan.AttemptID,
				Revision: plan.Revision, PlanSHA256: digest, Resources: owned,
			}
			other := claim
			other.LinkID = plan.PairID
			other.Resources.SNAT = []netip.Addr{otherSNAT}
			other.Resources.Priorities = []uint32{otherPriority}
			snapshot := wire.NativeGREInventory{
				Schema: wire.NativeGREInventorySchema, NodeID: plan.Exit.NodeID, Generation: plan.Exit.Generation,
				Revision: "1", ObservedAt: f.now, NativeGREv1: true, Resources: resources,
				Managed: []wire.NativeGREManagedClaim{claim, other},
			}
			if err := snapshot.Validate(plan.Exit.NodeID, f.now); err != nil {
				t.Fatalf("invalid inventory fixture: %v", err)
			}

			wantSNAT := append(slices.Clone(resources.SNAT), otherSNAT)
			wantPriorities := append(slices.Clone(resources.Priorities), otherPriority)
			for projection := 1; projection <= 2; projection++ {
				exit, err := occupiedResources(snapshot, plan, digest, nil)
				if err != nil {
					t.Fatalf("projection %d: %v", projection, err)
				}
				if !slices.Equal(exit.SNAT, wantSNAT) || !slices.Equal(exit.Priorities, wantPriorities) {
					t.Fatalf("projection %d: SNAT %v, priorities %v; want %v and %v",
						projection, exit.SNAT, exit.Priorities, wantSNAT, wantPriorities)
				}
				err = plan.Validate(f.admission.Pair, []wire.NativeGRELocalResources{f.admission.Resources[0], exit}, f.now)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("validation %d: got %v, want %v", projection, err, tc.wantErr)
				}
				if !slices.Equal(snatStorage, beforeSNAT) || !slices.Equal(priorityStorage, beforePriorities) {
					t.Fatalf("projection %d modified snapshot storage", projection)
				}
			}
		})
	}
}

func TestNativeGREInventoryTunnelLocalRoute(t *testing.T) {
	f := newFixture(t)
	plan := f.plan
	digest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for i, side := range []string{"entry", "exit"} {
		t.Run(side, func(t *testing.T) {
			ends := [2]wire.NativeGREEnd{plan.Entry, plan.Exit}
			local := ends[i].Inner
			localHost := netip.PrefixFrom(local.Addr(), 32)
			peerHost := netip.PrefixFrom(ends[1-i].Inner.Addr(), 32)
			otherRoute := netip.MustParsePrefix("203.0.113.32/28")
			awgSource := plan.Policies[0].Source
			for _, tc := range []struct {
				name               string
				owned              netip.Prefix
				foreign            bool
				projectionConflict bool
				wantValidation     error
			}{
				{name: "owned_local", owned: localHost},
				{name: "managed_peer", owned: peerHost, projectionConflict: true},
				{name: "foreign_duplicate", owned: localHost, foreign: true, wantValidation: wire.ErrNativeGREConflict},
				{name: "awg_source", owned: awgSource, projectionConflict: i == 0},
			} {
				t.Run(tc.name, func(t *testing.T) {
					storage := []netip.Prefix{localHost, netip.MustParsePrefix("203.0.113.64/28")}
					before := slices.Clone(storage)
					resources := f.admission.Resources[i]
					resources.Routes = storage[:0]
					if tc.foreign {
						resources.Routes = storage[:1]
					}
					claim := wire.NativeGREManagedClaim{
						LinkID: plan.LinkID, AttemptID: plan.AttemptID,
						Revision: plan.Revision, PlanSHA256: digest,
						Resources: wire.NativeGRELocalResources{
							NodeID: ends[i].NodeID, Routes: []netip.Prefix{local.Masked(), tc.owned},
						},
					}
					other := claim
					other.LinkID = plan.PairID
					other.Resources.Routes = []netip.Prefix{otherRoute}
					snapshot := wire.NativeGREInventory{
						Resources: resources, Managed: []wire.NativeGREManagedClaim{claim, other},
					}
					wantRoutes := append(slices.Clone(resources.Routes), otherRoute)

					for projection := 1; projection <= 2; projection++ {
						occupied, err := occupiedResources(snapshot, plan, digest, nil)
						if tc.projectionConflict {
							if !errors.Is(err, wire.ErrNativeGREConflict) {
								t.Fatalf("projection %d: expected managed route conflict, got %v", projection, err)
							}
						} else {
							if err != nil || !slices.Equal(occupied.Routes, wantRoutes) {
								t.Fatalf("projection %d: routes %v, want %v, error %v", projection, occupied.Routes, wantRoutes, err)
							}
							claims := slices.Clone(f.admission.Resources)
							claims[i] = occupied
							if err := plan.Validate(f.admission.Pair, claims, f.now); !errors.Is(err, tc.wantValidation) {
								t.Fatalf("validation %d: got %v, want %v", projection, err, tc.wantValidation)
							}
						}
						if !slices.Equal(storage, before) || !slices.Equal(snapshot.Managed[0].Resources.Routes, []netip.Prefix{local.Masked(), tc.owned}) {
							t.Fatalf("projection %d modified snapshot routes", projection)
						}
					}
				})
			}
		})
	}
}

func TestNativeGREInventoryPreparedSNATReservation(t *testing.T) {
	f := newPairFixture(t)
	prepared := f.shared
	prepared.Policies = prepared.Policies[:1]
	policy := prepared.Policies[0]
	digest, err := prepared.Digest()
	if err != nil {
		t.Fatal(err)
	}

	// Prepared has a fenced drawing and a reserved SNAT, but no open NAT rule.
	// The wire inventory reports that reservation under the exact plan owner.
	resources := wire.NativeGRELocalResources{
		NodeID: prepared.Exit.NodeID, Tunnels: []wire.NativeGRETunnelClaim{},
		Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{},
		Priorities: []uint32{}, SNAT: []netip.Addr{}, AssignedSNAT: f.resources[1].AssignedSNAT,
	}
	snapshot := wire.NativeGREInventory{
		Schema: wire.NativeGREInventorySchema, NodeID: prepared.Exit.NodeID, Generation: prepared.Exit.Generation,
		Revision: "1", ObservedAt: f.now, NativeGREv1: true, Resources: resources,
		Managed: []wire.NativeGREManagedClaim{{
			LinkID: prepared.LinkID, AttemptID: prepared.AttemptID, Revision: prepared.Revision, PlanSHA256: digest,
			Resources: wire.NativeGRELocalResources{
				NodeID: prepared.Exit.NodeID,
				Tunnels: []wire.NativeGRETunnelClaim{{
					LocalOuter: prepared.Exit.Outer, RemoteOuter: prepared.Entry.Outer, Key: prepared.Key,
				}},
				Addresses: []netip.Addr{prepared.Exit.Inner.Addr()},
				Routes:    []netip.Prefix{netip.PrefixFrom(prepared.Exit.Inner.Addr(), 32), policy.Source},
				Tables:    []uint32{policy.ExitTable}, Priorities: []uint32{policy.ExitPriority},
				SNAT: []netip.Addr{policy.SNAT}, AssignedSNAT: []netip.Addr{},
			},
		}},
	}
	if err := snapshot.Validate(prepared.Exit.NodeID, f.now); err != nil {
		t.Fatalf("invalid prepared inventory fixture: %v", err)
	}

	sameSNAT := f.independent
	sameSNAT.Policies = slices.Clone(sameSNAT.Policies)
	sameSNAT.Policies[0].SNAT = policy.SNAT
	// Prove the second plan is valid on its own with this same address.
	if err := sameSNAT.Validate(f.pair, f.resources, f.now); err != nil {
		t.Fatalf("independent plan without the prepared claim: %v", err)
	}

	for _, tc := range []struct {
		name     string
		plan     wire.NativeGREPlan
		wantSNAT []netip.Addr
		wantErr  error
	}{
		{name: "other_link_same_snat", plan: sameSNAT, wantSNAT: []netip.Addr{policy.SNAT}, wantErr: wire.ErrNativeGREConflict},
		{name: "other_link_different_snat", plan: f.independent, wantSNAT: []netip.Addr{policy.SNAT}},
		{name: "exact_owner", plan: prepared},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, err := tc.plan.Digest()
			if err != nil {
				t.Fatal(err)
			}
			exit, err := occupiedResources(snapshot, tc.plan, digest, nil)
			if err != nil {
				t.Fatalf("project prepared inventory: %v", err)
			}
			if !slices.Equal(exit.SNAT, tc.wantSNAT) {
				t.Fatalf("occupied SNAT %v, want %v", exit.SNAT, tc.wantSNAT)
			}
			err = tc.plan.Validate(f.pair, []wire.NativeGRELocalResources{f.resources[0], exit}, f.now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("validate against prepared inventory: got %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestNativeGREInventorySpentSNATReservation(t *testing.T) {
	f := newPairFixture(t)
	reserved := f.shared.Policies[0].SNAT
	sameSNAT := f.independent
	sameSNAT.Policies = slices.Clone(sameSNAT.Policies)
	sameSNAT.Policies[0].SNAT = reserved
	if err := sameSNAT.Validate(f.pair, f.resources, f.now); err != nil {
		t.Fatalf("plan without the spent reservation: %v", err)
	}

	end := f.shared.Exit
	// A verified spent nft table can retain a reservation after the live
	// rules and managed claim are gone. Both IPs are still assigned locally.
	snapshot := wire.NativeGREInventory{
		Schema: wire.NativeGREInventorySchema, NodeID: end.NodeID, Generation: end.Generation,
		Revision: "1", ObservedAt: f.now, NativeGREv1: true, Managed: []wire.NativeGREManagedClaim{},
		Resources: wire.NativeGRELocalResources{
			NodeID: end.NodeID, Tunnels: []wire.NativeGRETunnelClaim{},
			Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{}, Priorities: []uint32{},
			SNAT: []netip.Addr{reserved}, AssignedSNAT: f.resources[1].AssignedSNAT,
		},
	}
	if err := snapshot.Validate(end.NodeID, f.now); err != nil {
		t.Fatalf("invalid spent inventory fixture: %v", err)
	}
	for _, tc := range []struct {
		name    string
		plan    wire.NativeGREPlan
		wantErr error
	}{
		{name: "same_snat", plan: sameSNAT, wantErr: wire.ErrNativeGREConflict},
		{name: "different_snat", plan: f.independent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest, err := tc.plan.Digest()
			if err != nil {
				t.Fatal(err)
			}
			exit, err := occupiedResources(snapshot, tc.plan, digest, nil)
			if err != nil {
				t.Fatalf("project spent inventory: %v", err)
			}
			if !slices.Equal(exit.SNAT, []netip.Addr{reserved}) || !slices.Equal(exit.AssignedSNAT, f.resources[1].AssignedSNAT) {
				t.Fatalf("spent SNAT or assigned addresses lost: occupied %v, assigned %v", exit.SNAT, exit.AssignedSNAT)
			}
			err = tc.plan.Validate(f.pair, []wire.NativeGRELocalResources{f.resources[0], exit}, f.now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("validate against spent inventory: got %v, want %v", err, tc.wantErr)
			}
		})
	}
}
