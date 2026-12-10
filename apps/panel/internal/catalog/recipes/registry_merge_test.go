package recipes

import "testing"

func TestMergeRegistryPrecedenceAndFilters(t *testing.T) {
	op := []RegistryRecipe{{"id":"same", "protocol":"xray", "name":"operator"}}
	src := []registrySourceResult{{ID:"community", Name:"Community", Trusted:true, Recipes:[]RegistryRecipe{{"id":"same", "protocol":"xray", "name":"source"},{"id":"other", "protocol":"awg", "region":"RU"}}}}
	builtin := []RegistryRecipe{{"id":"same", "protocol":"xray", "name":"builtin"},{"id":"global", "protocol":"awg"}}
	got, live := mergeRegistryRecipes(op, src, builtin, "xray", "")
	if len(got) != 1 || got[0]["name"] != "operator" || len(live) != 1 || live[0] != "same" { t.Fatalf("unexpected merge: %#v %#v", got, live) }
}

func TestMergeRegistryDefaultsRegionToGlobal(t *testing.T) {
	got, _ := mergeRegistryRecipes(nil, nil, []RegistryRecipe{{"id":"g", "protocol":"awg"}}, "awg", "GLOBAL")
	if len(got) != 1 { t.Fatalf("global recipe filtered: %#v", got) }
}
