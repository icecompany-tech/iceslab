package nativegre

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func productFixture(t *testing.T) (pairFixture, wire.NativeGREPlan, []ProductAssignment) {
	t.Helper()
	f := newPairFixture(t)
	tunnel := f.shared
	tunnel.Policies = nil
	return f, tunnel, []ProductAssignment{
		{ProductID: uuid.UUID{15: 81}, OwnerID: uuid.UUID{15: 91}, Class: CommonProduct, Ingress: AWGPeer, Policy: f.shared.Policies[0]},
		{ProductID: uuid.UUID{15: 82}, OwnerID: uuid.UUID{15: 92}, Class: GeminiProduct, Ingress: VLESSLocalSource, Policy: f.shared.Policies[1]},
		{ProductID: uuid.UUID{15: 83}, OwnerID: uuid.UUID{15: 93}, Class: PersonalProduct, Ingress: AWGPeer, Policy: f.shared.Policies[2]},
	}
}

func TestPlanProductsSharesTunnelAndIsolatesRemoval(t *testing.T) {
	f, tunnel, desired := productFixture(t)
	initial, err := PlanProducts(f.pair, f.resources, nil, tunnel, []ProductAssignment{desired[2], desired[0], desired[1]}, nil, f.now)
	if err != nil {
		t.Fatal(err)
	}
	wirePlan := initial.WirePlan()
	if wirePlan.LinkID != tunnel.LinkID || wirePlan.Key != tunnel.Key ||
		wirePlan.Entry != tunnel.Entry || wirePlan.Exit != tunnel.Exit ||
		!slices.Equal(initial.Assignments(), desired) || !slices.Equal(wirePlan.Policies, f.shared.Policies) {
		t.Fatal("wrong physical tunnel, product mapping or per-source SNAT")
	}
	// Neither input slice order nor changes to returned copies can change the plan.
	wirePlan.Policies[0] = wire.NativeGREPolicy{}
	initial.Assignments()[0] = ProductAssignment{}
	original := initial.WirePlan()
	active := journalPairPlan(t, original, Active)
	if _, err := PlanProducts(f.pair, f.resources, []Record{active}, tunnel, desired, &initial, f.now); err != nil {
		t.Fatalf("exact reordered replay: %v", err)
	}
	if _, err := PlanProducts(f.pair, f.resources, []Record{active}, tunnel, desired, nil, f.now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("journal replay without ownership: %v", err)
	}
	ownerChanged := slices.Clone(desired)
	ownerChanged[0].OwnerID = uuid.UUID{15: 94}
	if _, err := PlanProducts(f.pair, f.resources, []Record{active}, tunnel, ownerChanged, &initial, f.now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("owner-only replay change: %v", err)
	}

	next := tunnel
	next.Revision, next.AttemptID = "2", uuid.UUID{15: 84}
	remaining := []ProductAssignment{desired[2], desired[0]}
	partial := active
	partial.Status, partial.EntryRevoked = Revoking, true
	for _, row := range []Record{active, partial} {
		if _, err := PlanProducts(f.pair, f.resources, []Record{row}, next, remaining, &initial, f.now); !errors.Is(err, wire.ErrNativeGREConflict) {
			t.Fatalf("successor before both revoke ACKs (%s): %v", row.Status, err)
		}
	}
	revoked := journalPairPlan(t, original, Revoked)
	after, err := PlanProducts(f.pair, f.resources, []Record{revoked}, next, remaining, &initial, f.now)
	if err != nil {
		t.Fatal(err)
	}
	projected := after.WirePlan()
	if projected.LinkID != original.LinkID || projected.Key != original.Key ||
		projected.Entry != original.Entry || projected.Exit != original.Exit ||
		!slices.Equal(projected.Policies, []wire.NativeGREPolicy{original.Policies[0], original.Policies[2]}) ||
		!slices.Equal(after.Assignments(), []ProductAssignment{desired[0], desired[2]}) {
		t.Fatal("removing Gemini changed the retained tunnel, owner, selector, SNAT or routing slot")
	}
	if _, err := PlanProducts(f.pair, f.resources, []Record{revoked}, next, nil, &initial, f.now); !errors.Is(err, ErrProductEmpty) {
		t.Fatalf("last product removal should require link withdrawal: %v", err)
	}

	// A later, independently authorized product can join the same tunnel
	// after the revision removing Gemini became the recorded predecessor.
	rejoined := next
	rejoined.Revision, rejoined.AttemptID = "3", uuid.UUID{15: 86}
	newGemini := desired[1]
	newGemini.ProductID, newGemini.OwnerID = uuid.UUID{15: 87}, uuid.UUID{15: 97}
	newGemini.Policy.Source = netip.MustParsePrefix("10.51.4.10/32")
	newGemini.Policy.SNAT = netip.MustParseAddr("198.51.100.13")
	newGemini.Policy.EntryTable, newGemini.Policy.ExitTable = 1004, 1004
	newGemini.Policy.EntryPriority, newGemini.Policy.ExitPriority = 2004, 2004
	restored, err := PlanProducts(f.pair, f.resources, []Record{journalPairPlan(t, projected, Revoked)}, rejoined,
		[]ProductAssignment{desired[2], newGemini, desired[0]}, &after, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored.Assignments(), []ProductAssignment{desired[0], newGemini, desired[2]}) {
		t.Fatal("joining a new product changed the retained owners or policies")
	}
}

func TestPlanProductsRejectsAmbiguousAssignments(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*pairFixture, []ProductAssignment)
		want error
	}{
		{"duplicate class", func(_ *pairFixture, d []ProductAssignment) { d[1].Class = d[0].Class }, ErrProductAssignment},
		{"duplicate product", func(_ *pairFixture, d []ProductAssignment) { d[1].ProductID = d[0].ProductID }, ErrProductAssignment},
		{"missing owner", func(_ *pairFixture, d []ProductAssignment) { d[1].OwnerID = uuid.Nil }, ErrProductAssignment},
		{"direct", func(_ *pairFixture, d []ProductAssignment) { d[1].Ingress = "direct" }, ErrProductAssignment},
		{"interserver proxy", func(_ *pairFixture, d []ProductAssignment) { d[1].Ingress = "vless_proxy" }, ErrProductAssignment},
		{"AWG prefix", func(_ *pairFixture, d []ProductAssignment) {
			d[0].Policy.Source = netip.MustParsePrefix("10.51.1.0/24")
		}, ErrProductAssignment},
		{"same source across ingress kinds", func(_ *pairFixture, d []ProductAssignment) { d[1].Policy.Source = d[0].Policy.Source }, wire.ErrNativeGREConflict},
		{"same SNAT", func(_ *pairFixture, d []ProductAssignment) { d[1].Policy.SNAT = d[0].Policy.SNAT }, wire.ErrNativeGREConflict},
		{"source aliases SNAT", func(_ *pairFixture, d []ProductAssignment) {
			d[1].Policy.Source = netip.PrefixFrom(d[0].Policy.SNAT, 32)
		}, wire.ErrNativeGREConflict},
		{"same entry table", func(_ *pairFixture, d []ProductAssignment) { d[1].Policy.EntryTable = d[0].Policy.EntryTable }, wire.ErrNativeGREConflict},
		{"same exit priority", func(_ *pairFixture, d []ProductAssignment) { d[1].Policy.ExitPriority = d[0].Policy.ExitPriority }, wire.ErrNativeGREConflict},
		{"SNAT not in exit inventory", func(_ *pairFixture, d []ProductAssignment) { d[1].Policy.SNAT = netip.MustParseAddr("198.51.100.99") }, wire.ErrNativeGREInvalid},
		{"pair not approved", func(f *pairFixture, _ []ProductAssignment) { f.pair.Approved = false }, wire.ErrNativeGREInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tunnel, desired := productFixture(t)
			tc.edit(&f, desired)
			if _, err := PlanProducts(f.pair, f.resources, nil, tunnel, desired, nil, f.now); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestPlanProductsRejectsReplacementResourceTransfer(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*wire.NativeGREPlan, []ProductAssignment)
		want error
	}{
		{"different owner", func(_ *wire.NativeGREPlan, d []ProductAssignment) { d[0].OwnerID = uuid.UUID{15: 94} }, ErrProductTransfer},
		{"different ingress", func(_ *wire.NativeGREPlan, d []ProductAssignment) { d[0].Ingress = VLESSLocalSource }, ErrProductTransfer},
		{"different class", func(_ *wire.NativeGREPlan, d []ProductAssignment) { d[0].Class = GeminiProduct }, ErrProductTransfer},
		{"different egress IP", func(_ *wire.NativeGREPlan, d []ProductAssignment) {
			d[0].Policy.SNAT = netip.MustParseAddr("198.51.100.13")
		}, ErrProductTransfer},
		{"different selector", func(_ *wire.NativeGREPlan, d []ProductAssignment) {
			d[0].Policy.Source = netip.MustParsePrefix("10.51.9.10/32")
		}, ErrProductTransfer},
		{"new product in occupied class", func(_ *wire.NativeGREPlan, d []ProductAssignment) { d[0].ProductID = uuid.UUID{15: 85} }, ErrProductTransfer},
		{"different tunnel key", func(p *wire.NativeGREPlan, _ []ProductAssignment) { p.Key++ }, ErrProductTransfer},
		{"same attempt", func(p *wire.NativeGREPlan, _ []ProductAssignment) { p.AttemptID = uuid.UUID{15: 19} }, ErrStaleRevision},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tunnel, desired := productFixture(t)
			// Use a known revision and attempt so a replay cannot become a replacement.
			tunnel.AttemptID = uuid.UUID{15: 19}
			initial, err := PlanProducts(f.pair, f.resources, nil, tunnel, desired, nil, f.now)
			if err != nil {
				t.Fatal(err)
			}
			tunnel.Revision, tunnel.AttemptID = "2", uuid.UUID{15: 84}
			retained := []ProductAssignment{desired[0], desired[2]}
			tc.edit(&tunnel, retained)
			revoked := journalPairPlan(t, initial.WirePlan(), Revoked)
			if _, err := PlanProducts(f.pair, f.resources, []Record{revoked}, tunnel, retained, &initial, f.now); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestPlanProductsRejectsReuseOfDepartingProductResources(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(wire.NativeGREPolicy, *wire.NativeGREPolicy)
	}{
		{"source", func(old wire.NativeGREPolicy, next *wire.NativeGREPolicy) { next.Source = old.Source }},
		{"SNAT", func(old wire.NativeGREPolicy, next *wire.NativeGREPolicy) { next.SNAT = old.SNAT }},
		{"entry table", func(old wire.NativeGREPolicy, next *wire.NativeGREPolicy) { next.EntryTable = old.EntryTable }},
		{"exit priority", func(old wire.NativeGREPolicy, next *wire.NativeGREPolicy) { next.ExitPriority = old.ExitPriority }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, tunnel, desired := productFixture(t)
			initial, err := PlanProducts(f.pair, f.resources, nil, tunnel, desired[:2], nil, f.now)
			if err != nil {
				t.Fatal(err)
			}
			tunnel.Revision, tunnel.AttemptID = "2", uuid.UUID{15: 84}
			retained := []ProductAssignment{desired[0], desired[2]}
			tc.edit(desired[1].Policy, &retained[1].Policy)
			revoked := journalPairPlan(t, initial.WirePlan(), Revoked)
			if _, err := PlanProducts(f.pair, f.resources, []Record{revoked}, tunnel, retained, &initial, f.now); !errors.Is(err, ErrProductTransfer) {
				t.Fatalf("reassigned departing product's resource: %v", err)
			}
		})
	}
}
