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

func TestValidateRegistryRecipeSchemaRules(t *testing.T) {
	valid := RegistryRecipe{"schemaVersion":float64(2),"id":"x","protocol":"xray","subprotocol":"vless","engine":"native","emoji":"x","name":"X","description":"d","details":"details","dpiResistance":float64(3),"speed":float64(3),"apply":map[string]any{}}
	if err := validateRegistryRecipe(valid); err != nil { t.Fatal(err) }
	for _, bad := range []RegistryRecipe{{"schemaVersion":float64(2),"id":"x","protocol":"xray","name":"X","apply":map[string]any{}},{"schemaVersion":float64(2),"id":"x","protocol":"awg","name":"X","subprotocol":"vless","apply":map[string]any{}}} {
		if err := validateRegistryRecipe(bad); err == nil { t.Fatalf("accepted invalid recipe %#v", bad) }
	}
	bad := RegistryRecipe{"schemaVersion":float64(2),"id":"x","protocol":"xray","subprotocol":"vmess","engine":"native","emoji":"x","name":"X","description":"d","details":"details","dpiResistance":float64(3),"speed":float64(3),"apply":map[string]any{"xraySubprotocol":"vless","xraySecurity":"reality"}}
	if err := validateRegistryRecipe(bad); err == nil { t.Fatal("accepted contradictory xray recipe") }
}
