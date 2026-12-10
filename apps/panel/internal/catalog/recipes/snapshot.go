package recipes

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed recipes.snapshot.json
var recipeSnapshotFS embed.FS

type recipeSnapshot struct {
	Repo       string           `json:"repo"`
	Commit     string           `json:"commit"`
	IndexSHA256 string          `json:"indexSha256"`
	Recipes    []RegistryRecipe `json:"recipes"`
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
		version, _ := r["schemaVersion"].(float64); id, _ := r["id"].(string); protocol, _ := r["protocol"].(string)
		if version != 2 || id == "" || protocol == "" {
			return recipeSnapshot{}, fmt.Errorf("invalid recipe snapshot entry %d", i)
		}
		if _, ok := seen[id]; ok {
			return recipeSnapshot{}, fmt.Errorf("duplicate recipe snapshot id %q", id)
		}
		seen[id] = struct{}{}
	}
	return s, nil
}

func builtinRegistryRecipes() ([]RegistryRecipe, error) {
	s, err := loadRecipeSnapshot(); if err != nil { return nil, err }
	out := make([]RegistryRecipe, len(s.Recipes)); for i, raw := range s.Recipes { out[i] = make(RegistryRecipe, len(raw)); for k, v := range raw { out[i][k] = v }; out[i]["sourceId"], out[i]["sourceName"] = "builtin", "builtin"; out[i]["verified"] = false }
	return out, nil
}
