package contract

import (
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
)

type nativeGREFixture struct {
	plan        NativeGREPlan
	pair        NativeGREPair
	occupied    []NativeGRELocalResources
	entry, exit NativeGREAgent
	left, right NativeGREACK
	now         time.Time
}

func newNativeGREFixture(t *testing.T) nativeGREFixture {
	t.Helper()
	id := func(n byte) uuid.UUID { return uuid.UUID{15: n} }
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	entry := NativeGREPairSide{NodeID: id(1), Outer: netip.MustParseAddr("192.0.2.10")}
	exit := NativeGREPairSide{NodeID: id(2), Outer: netip.MustParseAddr("192.0.2.20")}
	pair := NativeGREPair{ID: id(3), Approved: true, Entry: entry, Exit: exit}
	plan := NativeGREPlan{
		PairID: pair.ID, LinkID: id(4), AttemptID: id(5), Revision: "12",
		Entry: NativeGREEnd{NativeGREPairSide: entry, Generation: id(6), Inner: netip.MustParsePrefix("10.80.0.0/31")},
		Exit:  NativeGREEnd{NativeGREPairSide: exit, Generation: id(7), Inner: netip.MustParsePrefix("10.80.0.1/31")},
		Key:   700, MTU: 1400, IssuedAt: now.Add(-time.Second), ValidUntil: now.Add(29 * time.Second),
		Policies: []NativeGREPolicy{
			{Source: netip.MustParsePrefix("10.51.0.0/24"), SNAT: netip.MustParseAddr("198.51.100.12"), EntryTable: 1001, EntryPriority: 2001, ExitTable: 1001, ExitPriority: 2001},
			{Source: netip.MustParsePrefix("10.51.1.23/32"), SNAT: netip.MustParseAddr("198.51.100.13"), EntryTable: 1002, EntryPriority: 2002, ExitTable: 1002, ExitPriority: 2002},
		},
	}
	digest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ack := func(end NativeGREEnd) NativeGREACK {
		return NativeGREACK{
			NodeID: end.NodeID, Generation: end.Generation, PlanSHA256: digest, Revision: plan.Revision,
			ObservedAt: now, OuterMTU: 1500, KernelGRE: true, PeerRoute: true, Protocol47: true, ReturnPath: true, PMTUAndMSS: true,
			Egress: []NativeGREEgressACK{
				{Source: plan.Policies[0].Source, SNAT: plan.Policies[0].SNAT, TCP: true, UDP: true, ICMP: true},
				{Source: plan.Policies[1].Source, SNAT: plan.Policies[1].SNAT, TCP: true, UDP: true, ICMP: true},
			},
		}
	}
	return nativeGREFixture{
		plan: plan, pair: pair, now: now,
		occupied: []NativeGRELocalResources{
			{NodeID: entry.NodeID},
			{NodeID: exit.NodeID, AssignedSNAT: []netip.Addr{plan.Policies[0].SNAT, plan.Policies[1].SNAT}},
		},
		entry: NativeGREAgent{NodeID: entry.NodeID, Generation: plan.Entry.Generation, NativeGREv1: true},
		exit:  NativeGREAgent{NodeID: exit.NodeID, Generation: plan.Exit.Generation, NativeGREv1: true},
		left:  ack(plan.Entry), right: ack(plan.Exit),
	}
}

func TestNativeGREPlanRoundTripAndReady(t *testing.T) {
	f := newNativeGREFixture(t)
	// A distinct key on the approved pair and claims on unrelated nodes do
	// not reserve this plan's resources.
	f.occupied[0].Tunnels = []NativeGRETunnelClaim{{LocalOuter: f.plan.Entry.Outer, RemoteOuter: f.plan.Exit.Outer, Key: f.plan.Key + 1}}
	f.occupied = append(f.occupied, NativeGRELocalResources{NodeID: uuid.UUID{15: 10}, Routes: []netip.Prefix{f.plan.Entry.Inner.Masked()}})
	raw, err := json.Marshal(f.plan)
	if err != nil {
		t.Fatal(err)
	}
	var decoded NativeGREPlan
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Ready(f.pair, f.occupied, f.entry, f.exit, f.left, f.right, f.now); err != nil {
		t.Fatalf("both ends confirmed the exact plan: %v", err)
	}
}

func TestNativeGRERejectsInvalidOrConflictingPlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*nativeGREFixture)
		want error
	}{
		{"unapproved", func(f *nativeGREFixture) { f.pair.Approved = false }, ErrNativeGREInvalid},
		{"replaced pair", func(f *nativeGREFixture) { f.pair.ID = uuid.UUID{15: 14} }, ErrNativeGREInvalid},
		{"swapped endpoints", func(f *nativeGREFixture) { f.pair.Entry, f.pair.Exit = f.pair.Exit, f.pair.Entry }, ErrNativeGREInvalid},
		{"outer changed", func(f *nativeGREFixture) { f.pair.Exit.Outer = netip.MustParseAddr("192.0.2.77") }, ErrNativeGREInvalid},
		{"same node", func(f *nativeGREFixture) {
			f.plan.Exit.NodeID, f.pair.Exit.NodeID = f.plan.Entry.NodeID, f.plan.Entry.NodeID
		}, ErrNativeGREInvalid},
		{"zero generation", func(f *nativeGREFixture) { f.plan.Exit.Generation = uuid.Nil }, ErrNativeGREInvalid},
		{"revision alias", func(f *nativeGREFixture) { f.plan.Revision = "012" }, ErrNativeGREInvalid},
		{"no key", func(f *nativeGREFixture) { f.plan.Key = 0 }, ErrNativeGREInvalid},
		{"MTU", func(f *nativeGREFixture) { f.plan.MTU = NativeGREMaxMTU + 1 }, ErrNativeGREInvalid},
		{"expired", func(f *nativeGREFixture) { f.now = f.plan.ValidUntil }, ErrNativeGREInvalid},
		{"future plan", func(f *nativeGREFixture) { f.now = f.plan.IssuedAt.Add(-time.Nanosecond) }, ErrNativeGREInvalid},
		{"renewal cannot reuse an old issue time", func(f *nativeGREFixture) { f.plan.ValidUntil = f.plan.ValidUntil.Add(time.Nanosecond) }, ErrNativeGREInvalid},
		{"inner mismatch", func(f *nativeGREFixture) { f.plan.Exit.Inner = netip.MustParsePrefix("10.80.0.3/31") }, ErrNativeGREInvalid},
		{"IPv6 source", func(f *nativeGREFixture) { f.plan.Policies[0].Source = netip.MustParsePrefix("2001:db8::/64") }, ErrNativeGREInvalid},
		{"whole IPv4 table", func(f *nativeGREFixture) { f.plan.Policies[0].Source = netip.MustParsePrefix("0.0.0.0/0") }, ErrNativeGREInvalid},
		{"IPv4 mapped alias", func(f *nativeGREFixture) { f.plan.Policies[0].SNAT = netip.MustParseAddr("::ffff:198.51.100.12") }, ErrNativeGREInvalid},
		{"source overlaps tunnel", func(f *nativeGREFixture) { f.plan.Policies[0].Source = f.plan.Entry.Inner.Masked() }, ErrNativeGREConflict},
		{"source overlaps source", func(f *nativeGREFixture) { f.plan.Policies[0].Source = netip.MustParsePrefix("10.51.0.0/16").Masked() }, ErrNativeGREConflict},
		{"default table", func(f *nativeGREFixture) { f.plan.Policies[0].EntryTable = 254 }, ErrNativeGREInvalid},
		{"planned SNAT collision", func(f *nativeGREFixture) { f.plan.Policies[1].SNAT = f.plan.Policies[0].SNAT }, ErrNativeGREConflict},
		{"planned table collision", func(f *nativeGREFixture) { f.plan.Policies[1].ExitTable = f.plan.Policies[0].ExitTable }, ErrNativeGREConflict},
		{"planned priority collision", func(f *nativeGREFixture) { f.plan.Policies[1].EntryPriority = f.plan.Policies[0].EntryPriority }, ErrNativeGREConflict},
		{"missing exit inventory", func(f *nativeGREFixture) { f.occupied = f.occupied[:1] }, ErrNativeGREInvalid},
		{"SNAT ownership absent", func(f *nativeGREFixture) { f.occupied[1].AssignedSNAT = nil }, ErrNativeGREInvalid},
		{"existing reciprocal GRE key", func(f *nativeGREFixture) {
			f.occupied[1].Tunnels = []NativeGRETunnelClaim{{LocalOuter: f.plan.Exit.Outer, RemoteOuter: f.plan.Entry.Outer, Key: f.plan.Key}}
		}, ErrNativeGREConflict},
		{"existing route", func(f *nativeGREFixture) {
			f.occupied[0].Routes = []netip.Prefix{netip.MustParsePrefix("10.51.0.0/16").Masked()}
		}, ErrNativeGREConflict},
		{"existing address", func(f *nativeGREFixture) { f.occupied[1].Addresses = []netip.Addr{f.plan.Exit.Inner.Addr()} }, ErrNativeGREConflict},
		{"existing SNAT", func(f *nativeGREFixture) { f.occupied[1].SNAT = []netip.Addr{f.plan.Policies[1].SNAT} }, ErrNativeGREConflict},
		{"existing table", func(f *nativeGREFixture) { f.occupied[0].Tables = []uint32{f.plan.Policies[1].EntryTable} }, ErrNativeGREConflict},
		{"existing priority", func(f *nativeGREFixture) { f.occupied[1].Priorities = []uint32{f.plan.Policies[1].ExitPriority} }, ErrNativeGREConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeGREFixture(t)
			tc.edit(&f)
			if err := f.plan.Validate(f.pair, f.occupied, f.now); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestNativeGRERequiresFreshTwoSidedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*nativeGREFixture)
	}{
		{"unsupported agent", func(f *nativeGREFixture) { f.exit.NativeGREv1 = false }},
		{"one-sided receipt", func(f *nativeGREFixture) { f.right = NativeGREACK{} }},
		{"entry replayed as exit", func(f *nativeGREFixture) { f.right = f.left }},
		{"agent restarted", func(f *nativeGREFixture) { f.exit.Generation = uuid.UUID{15: 8} }},
		{"stale ACK generation", func(f *nativeGREFixture) { f.right.Generation = uuid.UUID{15: 8} }},
		{"stale revision", func(f *nativeGREFixture) { f.left.Revision = "11" }},
		{"old receipt", func(f *nativeGREFixture) { f.left.ObservedAt = f.plan.IssuedAt.Add(-time.Nanosecond) }},
		{"future receipt", func(f *nativeGREFixture) { f.right.ObservedAt = f.now.Add(time.Nanosecond) }},
		{"changed plan", func(f *nativeGREFixture) { f.plan.AttemptID = uuid.UUID{15: 9} }},
		{"insufficient outer MTU", func(f *nativeGREFixture) { f.right.OuterMTU = f.plan.MTU + 27 }},
		{"kernel unavailable", func(f *nativeGREFixture) { f.left.KernelGRE = false }},
		{"recursive peer route", func(f *nativeGREFixture) { f.left.PeerRoute = false }},
		{"protocol 47 failed", func(f *nativeGREFixture) { f.right.Protocol47 = false }},
		{"return path failed", func(f *nativeGREFixture) { f.right.ReturnPath = false }},
		{"PMTU or MSS failed", func(f *nativeGREFixture) { f.right.PMTUAndMSS = false }},
		{"UDP probe failed", func(f *nativeGREFixture) { f.left.Egress[0].UDP = false }},
		{"ICMP probe failed", func(f *nativeGREFixture) { f.left.Egress[0].ICMP = false }},
		{"TCP probe failed", func(f *nativeGREFixture) { f.right.Egress[1].TCP = false }},
		{"different egress", func(f *nativeGREFixture) { f.right.Egress[0].SNAT = f.plan.Policies[1].SNAT }},
		{"duplicated egress receipt", func(f *nativeGREFixture) { f.left.Egress[1] = f.left.Egress[0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNativeGREFixture(t)
			tc.edit(&f)
			if err := f.plan.Ready(f.pair, f.occupied, f.entry, f.exit, f.left, f.right, f.now); !errors.Is(err, ErrNativeGREUnready) {
				t.Fatalf("got %v, want unready", err)
			}
		})
	}
}
