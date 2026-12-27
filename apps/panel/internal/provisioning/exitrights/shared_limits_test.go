package exitrights

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestIP03SharedPoolLimits(t *testing.T) {
	pool := "public"
	catalog := []Candidate{
		testCandidate("a", pool, ScopeShared), testCandidate("b", pool, ScopeShared),
		testCandidate("private", pool, ScopePersonal), testCandidate("other", "elsewhere", ScopeShared),
	}
	catalog[0].Weight = 4
	catalog[2].OwnerID = "owner"
	original := slices.Clone(catalog)
	standard := SharedLimits{Soft: 3, Hard: 4}
	override := SharedLimits{Soft: 1, Hard: 2}
	limits, err := WithSharedLimits(catalog, pool, standard, map[string]SharedLimits{"a": override})
	if err != nil || !slices.Equal(original, catalog) || !slices.Equal(original[2:], limits[2:]) {
		t.Fatal("limits changed the input or a foreign resource")
	}
	a, err := NewAllocator(limits)
	if err != nil {
		t.Fatal(err)
	}
	var requests []Request
	for i, want := range []string{"a", "b", "b", "b", "a", "b"} {
		r := testSharedRequest(fmt.Sprint(i), pool, "base")
		requests = append(requests, r)
		row, err := a.Assign(r)
		if err != nil || row.CandidateID != want {
			t.Fatalf("user %d, wanted %s: %v", i, want, err)
		}
		r.Protocol = "amneziawg"
		if again, err := a.Assign(r); err != nil || again != row {
			t.Fatal("protocol changed slot")
		}
	}
	saved := a.Assignments()
	if a.Load("a") != 2 || a.Load("b") != 4 {
		t.Fatal("unexpected load")
	}
	if _, err := a.Assign(testSharedRequest("extra", pool, "base")); !errors.Is(err, ErrCapacity) {
		t.Fatal("hard limit bypassed")
	}
	policy := SharedPoolPolicy{PoolID: pool, Defaults: standard, Overrides: map[string]SharedLimits{"a": override}}
	lost, err := RestoreAllocatorAfterLoss(limits, catalog[1:], saved, requests, nil, policy)
	if err != nil || !slices.Equal(lost.Assignments(), saved) {
		t.Fatalf("known missing override: %v", err)
	}
	if _, err := lost.PreviewSharedRecovery("a", requests); !errors.Is(err, ErrCapacity) {
		t.Fatal("surviving hard cap lost")
	}
	policy.Defaults.Hard = 6
	lost, err = RestoreAllocatorAfterLoss(limits, catalog[1:], saved, requests, nil, policy)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := lost.PreviewSharedRecovery("a", requests)
	if err != nil || len(plan.Moves()) != 2 {
		t.Fatal("missing address not recoverable")
	}
	for _, id := range []string{"unknown", "private", "other"} {
		policy.Overrides = map[string]SharedLimits{id: override}
		if _, err := RestoreAllocatorAfterLoss(limits, catalog[1:2], saved, requests, nil, policy); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("foreign dormant override")
		}
	}
	pilot, err := WithSharedLimits(catalog, pool, SharedLimits{Soft: 50, Hard: 100}, nil)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := RestoreAllocator(pilot, saved, requests)
	if err != nil || !slices.Equal(saved, restarted.Assignments()) {
		t.Fatal("new thresholds displaced users")
	}
	for _, id := range []string{"unknown", "private", "other"} {
		if _, err := WithSharedLimits(catalog, pool, standard, map[string]SharedLimits{id: override}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("invalid override accepted")
		}
	}
	if _, err := WithSharedLimits(catalog, "absent", standard, nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("unknown pool")
	}
	for _, bad := range []SharedLimits{{}, {Soft: -1, Hard: 1}, {Soft: 3, Hard: 2}} {
		if _, err := WithSharedLimits(catalog, pool, bad, nil); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("invalid defaults")
		}
		if _, err := WithSharedLimits(catalog, pool, standard, map[string]SharedLimits{"b": bad}); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("invalid override")
		}
	}
}
