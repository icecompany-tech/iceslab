package recipes

import "testing"

func TestRecipeSnapshotMatchesSharedAsset(t *testing.T) {
	s, err := loadRecipeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Recipes) == 0 || s.Recipes[0].SchemaVersion != 2 {
		t.Fatalf("unexpected snapshot: %+v", s)
	}
	if len(pinnedRecipeIDs) != len(s.Recipes) {
		t.Fatalf("pinned ids %d, snapshot recipes %d", len(pinnedRecipeIDs), len(s.Recipes))
	}
	for _, r := range s.Recipes {
		if _, ok := pinnedRecipeIDs[r.ID]; !ok {
			t.Fatalf("snapshot id %q is missing from pinned registry", r.ID)
		}
	}
}
