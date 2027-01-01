package coreinstall

import (
	"encoding/json"
	"testing"
)

func TestInstallationIntentPreservesExactRecipe(t *testing.T) {
	in := BinaryCreateInput{Engine: "naive"}
	recipe := json.RawMessage(`{"n":9007199254740993,"text":"fixture"}`)
	raw, err := installationIntent(in, recipe)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"engine":"naive","recipe":{"n":9007199254740993,"text":"fixture"}}`; string(raw) != want {
		t.Fatal("stored recipe changed")
	}
	in = BinaryCreateInput{Engine: "xray", Release: "1.2.3"}
	raw, err = installationIntent(in, nil)
	if err != nil || string(raw) != `{"engine":"xray","release":"1.2.3"}` {
		t.Fatal("stored binary selection changed")
	}
}
