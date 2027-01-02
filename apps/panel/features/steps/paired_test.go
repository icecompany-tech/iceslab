package steps

import (
	"testing"

	"github.com/cucumber/godog"
)

func TestPairedSuffix(t *testing.T) {
	scenario := func(uri, name, step string) *godog.Scenario {
		return &godog.Scenario{Uri: uri, Name: name, Steps: []*godog.Step{{Text: step}}}
	}
	first := scenario("access.feature", "same outline", "request one")
	second := scenario("access.feature", "same outline", "request one")
	first.Id = "generated-a"
	second.Id = "generated-b"
	if pairedSuffix(first) != pairedSuffix(second) {
		t.Fatal("runner-specific IDs changed the fixture name")
	}
	for _, other := range []*godog.Scenario{
		scenario("access.feature", "same outline", "request two"),
		scenario("access.feature", "another scenario", "request one"),
		scenario("another.feature", "same outline", "request one"),
	} {
		if pairedSuffix(first) == pairedSuffix(other) {
			t.Fatal("distinct cases share a fixture name")
		}
	}
}
