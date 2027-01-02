package nativegre

import (
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type pairFixture struct {
	pair        wire.NativeGREPair
	resources   []wire.NativeGRELocalResources
	shared      wire.NativeGREPlan
	independent wire.NativeGREPlan
	now         time.Time
}

func newPairFixture(t *testing.T) pairFixture {
	t.Helper()
	f := newFixture(t)
	p := f.plan
	p.Policies = []wire.NativeGREPolicy{
		{Source: netip.MustParsePrefix("10.51.1.10/32"), SNAT: netip.MustParseAddr("198.51.100.10"), EntryTable: 1001, ExitTable: 1001, EntryPriority: 2001, ExitPriority: 2001},
		{Source: netip.MustParsePrefix("10.51.2.10/32"), SNAT: netip.MustParseAddr("198.51.100.11"), EntryTable: 1002, ExitTable: 1002, EntryPriority: 2002, ExitPriority: 2002},
		{Source: netip.MustParsePrefix("10.51.3.10/32"), SNAT: netip.MustParseAddr("198.51.100.12"), EntryTable: 1003, ExitTable: 1003, EntryPriority: 2003, ExitPriority: 2003},
	}
	q := p
	q.LinkID, q.AttemptID, q.Key = uuid.UUID{15: 51}, uuid.UUID{15: 52}, p.Key+1
	q.Entry.Inner, q.Exit.Inner = netip.MustParsePrefix("10.80.0.2/31"), netip.MustParsePrefix("10.80.0.3/31")
	q.Policies = []wire.NativeGREPolicy{
		{Source: netip.MustParsePrefix("10.52.0.0/24"), SNAT: netip.MustParseAddr("198.51.100.13"), EntryTable: 1004, ExitTable: 1004, EntryPriority: 2004, ExitPriority: 2004},
	}
	resources := f.admission.Resources
	resources[1].AssignedSNAT = []netip.Addr{
		p.Policies[0].SNAT, p.Policies[1].SNAT, p.Policies[2].SNAT, q.Policies[0].SNAT,
	}
	return pairFixture{pair: f.admission.Pair, resources: resources, shared: p, independent: q, now: f.now}
}

func journalPairPlan(t *testing.T, p wire.NativeGREPlan, status Status) Record {
	t.Helper()
	r := postgresRecord(t, p)
	r.Status = status
	r.EntryRevoked = status == Revoked
	r.ExitRevoked = status == Revoked
	return r
}

func (f pairFixture) validate(candidate wire.NativeGREPlan, rows ...Record) error {
	return ValidatePairPlan(f.pair, f.resources, rows, candidate, f.now)
}

func TestNativeGREPairThreeProductsShareOneTunnel(t *testing.T) {
	f := newPairFixture(t)
	first := f.shared
	// Common, Gemini and personal rules choose disjoint source IPv4
	// selectors before SNAT, independently of a client's source port.
	products := []string{"common", "gemini", "personal"}
	want := []string{"198.51.100.10", "198.51.100.11", "198.51.100.12"}
	for i, name := range products {
		if first.Policies[i].SNAT.String() != want[i] {
			t.Fatalf("%s has wrong egress address", name)
		}
	}
	if err := f.validate(first); err != nil {
		t.Fatalf("three policies on one tunnel: %v", err)
	}
	incumbent := journalPairPlan(t, first, Active)
	if err := f.validate(first, incumbent); err != nil {
		t.Fatalf("exact replay saw its own resources as a conflict: %v", err)
	}
	// A distinct link may reserve its own tunnel and routes on the same pair.
	if err := f.validate(f.independent, incumbent); err != nil {
		t.Fatalf("independent link: %v", err)
	}
	// This is the desired two-policy plan after deleting Gemini. Checking
	// its materials says nothing about a live, interruption-free handover.
	remaining := first
	remaining.Revision, remaining.AttemptID = "2", uuid.UUID{15: 53}
	remaining.Policies = []wire.NativeGREPolicy{first.Policies[0], first.Policies[2]}
	if err := f.validate(remaining, incumbent); !errors.Is(err, wire.ErrNativeGREConflict) {
		t.Fatalf("successor reused a live revision's resources: %v", err)
	}
	if err := f.validate(remaining, journalPairPlan(t, first, Revoked)); err != nil {
		t.Fatalf("two-policy desired plan: %v", err)
	}
	if remaining.Key != first.Key || remaining.Entry != first.Entry || remaining.Exit != first.Exit ||
		!reflect.DeepEqual(remaining.Policies, []wire.NativeGREPolicy{first.Policies[0], first.Policies[2]}) {
		t.Fatal("deleting Gemini changed retained policies or the desired shared tunnel")
	}
}

func TestNativeGREPairRejectsConflictingReservations(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*pairFixture)
	}{
		{"key", func(f *pairFixture) { f.independent.Key = f.shared.Key }},
		{"entry table", func(f *pairFixture) { f.independent.Policies[0].EntryTable = f.shared.Policies[0].EntryTable }},
		{"exit table", func(f *pairFixture) { f.independent.Policies[0].ExitTable = f.shared.Policies[0].ExitTable }},
		{"entry priority", func(f *pairFixture) { f.independent.Policies[0].EntryPriority = f.shared.Policies[0].EntryPriority }},
		{"exit priority", func(f *pairFixture) { f.independent.Policies[0].ExitPriority = f.shared.Policies[0].ExitPriority }},
		{"tunnel address", func(f *pairFixture) {
			f.independent.Entry.Inner, f.independent.Exit.Inner = f.shared.Entry.Inner, f.shared.Exit.Inner
		}},
		{"source contains another source", func(f *pairFixture) { f.independent.Policies[0].Source = netip.MustParsePrefix("10.51.2.0/24") }},
		{"source contains another tunnel", func(f *pairFixture) { f.independent.Policies[0].Source = f.shared.Entry.Inner.Masked() }},
		{"tunnel contains another source", func(f *pairFixture) {
			f.independent.Entry.Inner, f.independent.Exit.Inner = netip.MustParsePrefix("10.51.2.10/31"), netip.MustParsePrefix("10.51.2.11/31")
		}},
		{"SNAT", func(f *pairFixture) { f.independent.Policies[0].SNAT = f.shared.Policies[0].SNAT }},
		{"SNAT in another source", func(f *pairFixture) {
			f.independent.Policies[0].SNAT = f.shared.Policies[0].Source.Addr()
			f.resources[1].AssignedSNAT = append(f.resources[1].AssignedSNAT, f.independent.Policies[0].SNAT)
		}},
		{"SNAT in another tunnel", func(f *pairFixture) {
			f.independent.Policies[0].SNAT = f.shared.Exit.Inner.Addr()
			f.resources[1].AssignedSNAT = append(f.resources[1].AssignedSNAT, f.independent.Policies[0].SNAT)
		}},
		{"source contains existing SNAT", func(f *pairFixture) { f.independent.Policies[0].Source = netip.MustParsePrefix("198.51.100.8/30") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPairFixture(t)
			tc.edit(&f)
			if err := f.validate(f.independent); err != nil {
				t.Fatalf("candidate is not independently valid: %v", err)
			}
			if err := f.validate(f.independent, journalPairPlan(t, f.shared, Active)); !errors.Is(err, wire.ErrNativeGREConflict) {
				t.Fatalf("pair admitted a conflicting %s: %v", tc.name, err)
			}
		})
	}
}

func TestNativeGREPairHoldsClaimsUntilBothEndsWithdraw(t *testing.T) {
	f := newPairFixture(t)
	old := f.shared
	f.now = old.ValidUntil.Add(time.Second)
	f.independent.IssuedAt = f.now
	f.independent.ValidUntil = f.now.Add(wire.NativeGRELifetime)
	f.independent.Key = old.Key
	for _, status := range []Status{Applying, Active, Revoking, Revoked} {
		t.Run(string(status), func(t *testing.T) {
			row := journalPairPlan(t, old, status)
			if status == Revoking {
				row.EntryRevoked = true
			}
			err := f.validate(f.independent, row)
			if status == Revoked {
				if err != nil {
					t.Fatalf("completed revoke kept the key reserved: %v", err)
				}
			} else if !errors.Is(err, wire.ErrNativeGREConflict) {
				t.Fatalf("expired or partially withdrawn key released too early: %v", err)
			}
		})
	}
}

func TestNativeGREPairFencesJournalAndRevisions(t *testing.T) {
	f := newPairFixture(t)
	live := journalPairPlan(t, f.shared, Active)
	withdrawn := journalPairPlan(t, f.shared, Revoked)
	if err := f.validate(f.shared, withdrawn); !errors.Is(err, ErrWithdrawn) {
		t.Fatalf("tombstoned revision reopened: %v", err)
	}
	bad := f.shared
	bad.ValidUntil = f.now.Add(5 * time.Second)
	if err := f.validate(bad, live); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("same revision accepted with different material: %v", err)
	}
	bad = f.shared
	bad.Revision = "2"
	if err := f.validate(f.shared, journalPairPlan(t, bad, Revoked)); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("lower revision accepted: %v", err)
	}

	for _, tc := range []struct {
		name string
		edit func(*Record)
	}{
		{"foreign pair", func(r *Record) { r.Plan.PairID = uuid.UUID{15: 44} }},
		{"foreign node", func(r *Record) { r.Plan.Entry.NodeID = uuid.UUID{15: 45} }},
		{"corrupt digest", func(r *Record) { r.Plan.Key += 100 }},
		{"unknown status", func(r *Record) { r.Status = "unknown" }},
		{"incomplete tombstone", func(r *Record) { r.Status, r.EntryRevoked = Revoked, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := live
			tc.edit(&row)
			if err := f.validate(f.independent, row); !errors.Is(err, ErrStaleRevision) {
				t.Fatalf("failed open on journal data: %v", err)
			}
		})
	}
	if err := f.validate(f.independent, live, live); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("duplicate high-water mark accepted: %v", err)
	}
	f.pair.Approved = false
	if err := f.validate(f.independent); !errors.Is(err, wire.ErrNativeGREInvalid) {
		t.Fatalf("unapproved pair accepted: %v", err)
	}
}

func TestNativeGREPairRetainsIndependentInventory(t *testing.T) {
	f := newPairFixture(t)
	f.resources[0].Tables = []uint32{f.independent.Policies[0].EntryTable}
	f.resources[1].Routes = []netip.Prefix{netip.MustParsePrefix("10.90.0.0/24")}
	before := slices.Clone(f.resources[1].Routes)
	if err := f.validate(f.independent, journalPairPlan(t, f.shared, Active)); !errors.Is(err, wire.ErrNativeGREConflict) {
		t.Fatalf("pair reservations hid an independently occupied table: %v", err)
	}
	f.resources[0].Tables = nil
	if err := f.validate(f.independent, journalPairPlan(t, f.shared, Active)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.resources[1].Routes, before) || len(f.resources[0].Tunnels) != 0 {
		t.Fatal("validation mutated the caller's inventory")
	}
}
