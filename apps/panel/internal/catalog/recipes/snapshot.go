package recipes

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed recipes.snapshot.json
var recipeSnapshotFS embed.FS

type snapshotRecipe struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Protocol      string `json:"protocol"`
	Region        string `json:"region"`
}

type recipeSnapshot struct {
	Repo       string           `json:"repo"`
	Commit     string           `json:"commit"`
	IndexSHA256 string          `json:"indexSha256"`
	Recipes    []snapshotRecipe `json:"recipes"`
}

func loadRecipeSnapshot() (recipeSnapshot, error) {
	b, err := recipeSnapshotFS.ReadFile("recipes.snapshot.json")
	if err != nil {
		return recipeSnapshot{}, fmt.Errorf("read recipe snapshot: %w", err)
	}
	var s recipeSnapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return recipeSnapshot{}, fmt.Errorf("decode recipe snapshot: %w", err)
	}
	if s.Repo == "" || s.Commit == "" || len(s.Recipes) == 0 {
		return recipeSnapshot{}, fmt.Errorf("invalid recipe snapshot metadata")
	}
	seen := make(map[string]struct{}, len(s.Recipes))
	for i, r := range s.Recipes {
		if r.SchemaVersion != 2 || r.ID == "" || r.Protocol == "" {
			return recipeSnapshot{}, fmt.Errorf("invalid recipe snapshot entry %d", i)
		}
		if _, ok := seen[r.ID]; ok {
			return recipeSnapshot{}, fmt.Errorf("duplicate recipe snapshot id %q", r.ID)
		}
		seen[r.ID] = struct{}{}
	}
	return s, nil
}
