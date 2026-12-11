package corereleases

import (
	"encoding/json"
	"errors"
	"regexp"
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
	valid := func(key, pattern string) bool { return regexp.MustCompile(pattern).MatchString(got[key].(string)) }
	switch engine {
	case "naive":
		if !valid("caddy", `^v[0-9]+\.[0-9]+\.[0-9]+$`) || !valid("xcaddy", `^v[0-9]+\.[0-9]+\.[0-9]+$`) || !valid("forwardproxy", `^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$`) { return RecipeInstall{}, errors.New("RECIPE_INVALID") }
	case "amneziawg":
		if !valid("moduleTag", `^v(?:3\.1|1\.0)\.[0-9]+(?:-[0-9]+)?$`) || !valid("toolsTag", `^v(?:3\.1|1\.0)\.[0-9]+(?:-[0-9]+)?$`) || !valid("moduleCommit", `^[a-f0-9]{40}$`) || !valid("toolsCommit", `^[a-f0-9]{40}$`) { return RecipeInstall{}, errors.New("RECIPE_INVALID") }
	case "tproxy-server":
		if !valid("commit", `^[a-f0-9]{40}$`) { return RecipeInstall{}, errors.New("RECIPE_INVALID") }
	}
	return RecipeInstall{Engine: engine, Recipe: append(json.RawMessage(nil), raw...)}, nil
}
