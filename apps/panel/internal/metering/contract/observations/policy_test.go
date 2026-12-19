package observations

import (
	"github.com/google/uuid"
	"testing"
)

func TestFilterReach(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	got := FilterReach([]Sample{{ID: "a", UserID: a}, {ID: "b", UserID: b}}, map[uuid.UUID]bool{a: true})
	if len(got) != 1 || got[0].UserID != a {
		t.Fatalf("unexpected reach filter: %#v", got)
	}
}

func TestDecideThresholdActions(t *testing.T) {
	for _, tc := range []struct {
		name              string
		action            Action
		count, threshold  int64
		acted             bool
		annotate, disable bool
	}{
		{"record never acts", ActionRecord, 100, 10, false, false, false},
		{"below threshold", ActionDisable, 9, 10, false, false, false},
		{"notify annotates", ActionNotify, 10, 10, false, true, false},
		{"disable changes status", ActionDisable, 11, 10, false, true, true},
		{"already acted is idempotent", ActionDisable, 20, 10, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.action, tc.count, tc.threshold, 1, tc.acted)
			if got.ShouldAnnotate != tc.annotate || got.ShouldDisable != tc.disable {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
