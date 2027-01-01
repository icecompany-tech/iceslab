package cascades

import (
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

func TestReconcileDirectionsPreservesIdentityAndAllocatesNewTag(t *testing.T) {
	id := uuid.New()
	requested := []input.Direction{{ID: &id}, {CountryCode: strPtr("de")}}
	plans, next, err := ReconcileDirections([]StoredDirection{{ID: id, Tag: 7}}, requested, 8)
	if err != nil {
		t.Fatal(err)
	}
	if next != 9 || plans[0].ID != id || plans[0].Tag != 7 || plans[1].Tag != 8 {
		t.Fatalf("plans=%+v next=%d", plans, next)
	}
}

func TestReconcileDirectionsRejectsUnknownID(t *testing.T) {
	id := uuid.New()
	_, _, err := ReconcileDirections(nil, []input.Direction{{ID: &id}}, 1)
	if err == nil {
		t.Fatal("expected unknown direction error")
	}
}

func TestReconcileRetiredRegionTags(t *testing.T) {
	keep, remove := uuid.New(), uuid.New()
	old := []StoredDirection{{ID: keep, Tag: 1}, {ID: remove, Tag: 8}}
	for _, cursor := range []int{1, 9, 255, 256} {
		plans, next, err := ReconcileDirections(old, []input.Direction{{ID: &keep}}, cursor)
		if err != nil || len(plans) != 1 || plans[0].Tag != 1 || next != max(cursor, 9) {
			t.Fatalf("lost allocation history for cursor %d", cursor)
		}
		plans, after, err := ReconcileDirections(old[:1], []input.Direction{{}, {ID: &keep}}, next)
		if next == 256 {
			if err == nil || plans != nil || after != next {
				t.Fatal("exhaustion must survive deletion")
			}
		} else if err != nil || plans[0].Tag != next || plans[1].Tag != 1 || after != next+1 {
			t.Fatal("reused removed direction tag")
		}
	}
}

func strPtr(s string) *string { return &s }
