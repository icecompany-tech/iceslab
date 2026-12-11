package corereleases

import (
	"encoding/json"
	"errors"
)

// RecipeInstall is the immutable, validated recipe payload handed to the
// installer. It deliberately carries no release URL: recipes are interpreted
// by the agent's recipe installer rather than the binary release resolver.
type RecipeInstall struct {
	Engine string
	Recipe json.RawMessage
}

// ResolveRecipeInstall validates a stored/presented recipe against the same
// immutable engine contract exposed by RecipeDetail. Unknown fields and
// engine mismatches are rejected so a ticket cannot smuggle an alternate
// installer configuration.
func ResolveRecipeInstall(engine string, raw json.RawMessage) (RecipeInstall, error) {
	if _, ok := RecipeDetail(engine); !ok || len(raw) == 0 || string(raw) == "null" {
		return RecipeInstall{}, errors.New("RECIPE_INVALID")
	}
	var got map[string]any
	if json.Unmarshal(raw, &got) != nil || got["engine"] != engine {
		return RecipeInstall{}, errors.New("RECIPE_INVALID")
	}
	keys := map[string][]string{
		"naive": {"engine", "caddy", "xcaddy", "forwardproxy"},
		"amneziawg": {"engine", "moduleTag", "moduleCommit", "toolsTag", "toolsCommit"},
		"tproxy-server": {"engine", "commit"},
	}[engine]
	if len(got) != len(keys) {
		return RecipeInstall{}, errors.New("RECIPE_INVALID")
	}
	for _, key := range keys {
		if value, ok := got[key].(string); !ok || value == "" {
			return RecipeInstall{}, errors.New("RECIPE_INVALID")
		}
	}
	return RecipeInstall{Engine: engine, Recipe: append(json.RawMessage(nil), raw...)}, nil
}
