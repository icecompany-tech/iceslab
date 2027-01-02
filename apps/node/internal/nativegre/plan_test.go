package nativegre

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fixture struct {
	plan        NativeGREPlan
	pair        NativeGREPair
	entry, exit Observation
	now         time.Time
}

func testID(i byte) uuid.UUID {
	return uuid.UUID{6: 64, 8: 128, 15: i}
}

func testFixture() fixture {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	entry := NativeGREEnd{
		NativeGREPairSide: NativeGREPairSide{NodeID: testID(1), Outer: netip.MustParseAddr("192.0.2.1")},
		Generation:        testID(2), Inner: netip.MustParsePrefix("10.80.0.0/31"),
	}
	exit := NativeGREEnd{
		NativeGREPairSide: NativeGREPairSide{NodeID: testID(3), Outer: netip.MustParseAddr("192.0.2.2")},
		Generation:        testID(4), Inner: netip.MustParsePrefix("10.80.0.1/31"),
	}
	pair := NativeGREPair{ID: testID(5), Approved: true, Entry: entry.NativeGREPairSide, Exit: exit.NativeGREPairSide}
	policy := NativeGREPolicy{
		Source: netip.MustParsePrefix("10.81.1.0/24"), SNAT: netip.MustParseAddr("198.51.100.1"),
		EntryTable: 260, EntryPriority: 1600, ExitTable: 360, ExitPriority: 1700,
	}
	localPolicy := NativeGREPolicy{
		Source: netip.MustParsePrefix("10.82.1.9/32"), SNAT: netip.MustParseAddr("198.51.100.9"),
		EntryTable: 261, EntryPriority: 1601, ExitTable: 361, ExitPriority: 1701,
	}
	plan := NativeGREPlan{
		PairID: pair.ID, LinkID: testID(6), AttemptID: testID(7), Revision: "1",
		Entry: entry, Exit: exit, Key: 9, MTU: 1400, IssuedAt: now, ValidUntil: now.Add(30 * time.Second),
		Policies: []NativeGREPolicy{policy, localPolicy},
	}
	e1 := Observation{
		Namespace: 1001, Generation: entry.Generation, ObservedAt: now, Token: "entry-inventory",
		Claims:       NativeGRELocalResources{NodeID: entry.NodeID},
		Underlay:     Underlay{Interface: 5, Source: entry.Outer, Peer: exit.Outer, MTU: 1428},
		Origins:      []SelectorOrigin{{Source: policy.Source, Interface: 6}, {Source: localPolicy.Source, Local: true}},
		LocalSources: []netip.Addr{localPolicy.Source.Addr()},
		KernelGRE:    true, Protocol47: true, IPv4Forward: true, ReversePathOK: true,
	}
	e2 := Observation{
		Namespace: 1002, Generation: exit.Generation, ObservedAt: now, Token: "exit-inventory",
		Claims:    NativeGRELocalResources{NodeID: exit.NodeID, AssignedSNAT: []netip.Addr{policy.SNAT, localPolicy.SNAT}},
		Underlay:  Underlay{Interface: 7, Source: exit.Outer, Peer: entry.Outer, MTU: 1500},
		Egress:    Egress{Interface: 8, AssignedIPs: []netip.Addr{policy.SNAT, localPolicy.SNAT}},
		KernelGRE: true, Protocol47: true, IPv4Forward: true, ReversePathOK: true,
	}
	return fixture{plan: plan, pair: pair, entry: e1, exit: e2, now: now}
}

func TestCompileEntryAndExit(t *testing.T) {
	f := testFixture()
	entry, err := Compile(f.plan, f.pair, f.entry, f.exit.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	exit, err := Compile(f.plan, f.pair, f.exit, f.entry.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Netlink.Tunnel.RemoteOuter != exit.Netlink.Tunnel.LocalOuter ||
		exit.Netlink.Tunnel.RemoteInner != entry.Netlink.Tunnel.LocalInner.Addr() ||
		entry.Netlink.Owner.Digest != exit.Netlink.Owner.Digest || entry.Netlink.Tunnel.MTU != 1400 ||
		len(entry.Netlink.Tunnel.Name) != 14 || entry.Fence.Side != EntrySide || exit.Fence.Side != ExitSide {
		t.Fatal("endpoints do not mirror the plan")
	}
	for i, policy := range f.plan.Policies {
		entryRule, exitRule := entry.Netlink.Rules[i], exit.Netlink.Rules[i]
		if entryRule.From != policy.Source || entryRule.Ingress != f.entry.Origins[i] ||
			entryRule.Table != policy.EntryTable || entryRule.Priority != policy.EntryPriority ||
			exitRule.To != policy.Source || exitRule.Ingress.Interface != f.exit.Egress.Interface ||
			exitRule.Table != policy.ExitTable || exitRule.Priority != policy.ExitPriority {
			t.Fatal("incorrect selector or return policy")
		}
		entryRoute, exitRoute := entry.Netlink.Routes[2*i], exit.Netlink.Routes[2*i]
		if entryRoute.Destination != defaultIPv4 || exitRoute.Destination != policy.Source ||
			entryRoute.Kind != TunnelRoute || exitRoute.Kind != TunnelRoute ||
			entryRoute.Via != entry.Netlink.Tunnel.RemoteInner || exitRoute.Via != exit.Netlink.Tunnel.RemoteInner {
			t.Fatal("incorrect tunnel routing")
		}
		for _, drawing := range []Drawing{entry, exit} {
			terminal := drawing.Netlink.Routes[2*i+1]
			if terminal.Table != drawing.Netlink.Rules[i].Table || terminal.Kind != UnreachableRoute ||
				terminal.Destination != defaultIPv4 || terminal.Via.IsValid() || terminal.Metric <= drawing.Netlink.Routes[2*i].Metric {
				t.Fatal("dedicated table can fall back")
			}
			if drawing.Fence.Protocols != [3]uint8{6, 17, 1} || drawing.Fence.TCPMSS != 1360 ||
				!drawing.Fence.ValidUntil.Equal(f.plan.ValidUntil) {
				t.Fatal("incorrect fence")
			}
		}
		if entry.Fence.Policies[i].SNAT.IsValid() || exit.Fence.Policies[i].SNAT != policy.SNAT ||
			exit.Fence.ExitUplink != f.exit.Egress.Interface {
			t.Fatal("SNAT must bind only at exit")
		}
	}
}

func TestCompileRejectsUnconfirmedOrConflictingResources(t *testing.T) {
	cases := []struct {
		name string
		edit func(*fixture)
		want error
	}{
		{"unapproved", func(f *fixture) { f.pair.Approved = false }, ErrNativeGREInvalid},
		{"stale", func(f *fixture) { f.entry.ObservedAt = f.now.Add(-30 * time.Second) }, ErrNativeGREUnready},
		{"namespace", func(f *fixture) { f.entry.Namespace = 0 }, ErrNativeGREInvalid},
		{"generation", func(f *fixture) { f.entry.Generation = testID(50) }, ErrNativeGREInvalid},
		{"path-mtu", func(f *fixture) { f.entry.Underlay.MTU-- }, ErrNativeGREUnready},
		{"protocol-47", func(f *fixture) { f.entry.Protocol47 = false }, ErrNativeGREUnready},
		{"return", func(f *fixture) { f.entry.ReversePathOK = false }, ErrNativeGREUnready},
		{"foreign-interface", func(f *fixture) { f.entry.OccupiedNames = []string{tunnelName(f.plan.LinkID)} }, ErrNativeGREConflict},
		{"foreign-key", func(f *fixture) {
			f.entry.Claims.Tunnels = []NativeGRETunnelClaim{{LocalOuter: f.plan.Entry.Outer, RemoteOuter: f.plan.Exit.Outer, Key: f.plan.Key}}
		}, ErrNativeGREConflict},
		{"foreign-route", func(f *fixture) { f.exit.Claims.Routes = []netip.Prefix{f.plan.Policies[0].Source} }, ErrNativeGREConflict},
		{"foreign-table", func(f *fixture) { f.entry.Claims.Tables = []uint32{f.plan.Policies[0].EntryTable} }, ErrNativeGREConflict},
		{"foreign-priority", func(f *fixture) { f.exit.Claims.Priorities = []uint32{f.plan.Policies[0].ExitPriority} }, ErrNativeGREConflict},
		{"main-table", func(f *fixture) { f.plan.Policies[0].EntryTable = 254 }, ErrNativeGREInvalid},
		{"selector-ambiguous", func(f *fixture) { f.entry.Origins = append(f.entry.Origins, f.entry.Origins[0]) }, ErrNativeGREUnready},
		{"missing-local-address", func(f *fixture) { f.entry.LocalSources = nil }, ErrNativeGREUnready},
		{"peer-address-unassigned", func(f *fixture) { f.exit.Claims.AssignedSNAT = nil }, ErrNativeGREInvalid},
		{"overlapping-selectors", func(f *fixture) { f.plan.Policies[1].Source = netip.MustParsePrefix("10.81.1.5/32") }, ErrNativeGREConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := testFixture()
			tc.edit(&f)
			d, err := Compile(f.plan, f.pair, f.entry, f.exit.Claims, f.now)
			if !errors.Is(err, tc.want) || len(d.Netlink.Routes) != 0 || len(d.Fence.Policies) != 0 {
				t.Fatalf("unexpected projection or error, got %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("snat-on-different-uplink", func(t *testing.T) {
		f := testFixture()
		f.exit.Egress.AssignedIPs = f.exit.Egress.AssignedIPs[:1]
		if _, err := Compile(f.plan, f.pair, f.exit, f.entry.Claims, f.now); !errors.Is(err, ErrNativeGREUnready) {
			t.Fatalf("SNAT not bound to uplink: %v", err)
		}
	})
}
