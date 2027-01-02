package recipes

import "sort"

type registrySourceResult struct {
	ID      string
	Name    string
	Trusted bool
	Recipes []RegistryRecipe
	Failed  bool
	Problems []string
}

func mergeRegistryRecipes(operator []RegistryRecipe, sources []registrySourceResult, builtin []RegistryRecipe, protocol, region string) ([]RegistryRecipe, []string) {
	byID := make(map[string]RegistryRecipe)
	add := func(items []RegistryRecipe, sourceID, sourceName string, trusted bool) {
		for _, raw := range items {
			id, ok := raw["id"].(string); if !ok || id == "" { continue }
			copyOf := make(RegistryRecipe, len(raw)); for k, v := range raw { copyOf[k] = v }
			copyOf["sourceId"], copyOf["sourceName"] = sourceID, sourceName
			copyOf["verified"] = trusted
			if _, exists := byID[id]; !exists { byID[id] = copyOf }
		}
	}
	add(operator, "operator", "operator", false)
	for _, s := range sources { add(s.Recipes, s.ID, s.Name, s.Trusted) }
	add(builtin, "builtin", "builtin", false)
	ids := make([]string, 0, len(byID)); for id := range byID { ids = append(ids, id) }; sort.Strings(ids)
	out := make([]RegistryRecipe, 0, len(ids)); live := make([]string, 0, len(ids))
	for _, id := range ids {
		r := byID[id]
		if protocol != "" { p, _ := r["protocol"].(string); if p != protocol { continue } }
		if region != "" { v, _ := r["region"].(string); if v == "" { v = "GLOBAL" }; if v != region { continue } }
		out, live = append(out, r), append(live, id)
	}
	return out, live
}
