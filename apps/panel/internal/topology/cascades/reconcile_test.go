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

func strPtr(s string) *string { return &s }
