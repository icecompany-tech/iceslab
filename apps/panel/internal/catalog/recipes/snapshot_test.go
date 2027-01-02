package recipes

import "testing"

func TestRecipeSnapshotMatchesSharedAsset(t *testing.T) {
	s, err := loadRecipeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Recipes) == 0 || s.Recipes[0]["schemaVersion"] != float64(2) {
		t.Fatalf("unexpected snapshot: %+v", s)
	}
	pinned := pinnedRecipeIDs()
	if len(pinned) != len(s.Recipes) {
		t.Fatalf("pinned ids %d, snapshot recipes %d", len(pinned), len(s.Recipes))
	}
	for _, r := range s.Recipes {
		id, _ := r["id"].(string); if _, ok := pinned[id]; !ok {
			t.Fatalf("snapshot id %q is missing from pinned registry", id)
		}
	}
}

func TestBuiltinRegistryPreservesRecipeFields(t *testing.T) {
	recipes, err := builtinRegistryRecipes(); if err != nil { t.Fatal(err) }
	if len(recipes) == 0 || recipes[0]["name"] == nil || recipes[0]["apply"] == nil { t.Fatalf("recipe fields were lost: %#v", recipes[0]) }
}
