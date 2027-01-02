// Package features_test runs the scenarios of features/ (codex, BDD): Russian Gherkin
// through godog against the panel at PANEL_URL.
package features_test

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gherkin "github.com/cucumber/gherkin/go/v42"
	"github.com/cucumber/godog"
	messages "github.com/cucumber/messages/go/v34"

	"github.com/icecompany-tech/iceslab/apps/panel/features/steps"
)

func featureFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".feature") {
			out = append(out, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("no .feature files")
	}
	return out
}

// First, and with no panel: every file is Russian Gherkin that the parser reads as
// such. A file without `# language: ru` would be read as English, its steps
// would match nothing and the run would say "undefined", not "wrong language".
func TestTheFeaturesAreInRussian(t *testing.T) {
	russian := map[string]bool{"Допустим": true, "Когда": true, "Тогда": true, "И": true, "Но": true, "Пусть": true, "Дано": true, "К тому же": true, "Также": true, "Если": true, "Затем": true, "Иначе": true}
	for _, path := range featureFiles(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(raw), "# language: ru\n") {
			t.Errorf("%s: the first line is not `# language: ru`", path)
		}
		doc, err := gherkin.ParseGherkinDocument(strings.NewReader(string(raw)), (&messages.Incrementing{}).NewId)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if doc.Feature == nil || doc.Feature.Language != "ru" || doc.Feature.Keyword != "Функция" {
			t.Errorf("%s: not read as Russian: %+v", path, doc.Feature)
			continue
		}
		scenarios := 0
		for _, child := range doc.Feature.Children {
			if child.Scenario == nil {
				continue
			}
			scenarios++
			for _, step := range child.Scenario.Steps {
				if !russian[strings.TrimSpace(step.Keyword)] {
					t.Errorf("%s:%d: step keyword %q is not Russian", path, step.Location.Line, step.Keyword)
				}
			}
		}
		if scenarios == 0 {
			t.Errorf("%s: no scenario", path)
		}
	}
}

// The scenarios against a running panel: the old backend directly, or iceslab api in
// front of it, by PANEL_URL. Without PANEL_URL there is nothing to ask, and the
// skip says so; FEATURES_REQUIRED=1 turns that into a failure.
func TestScenarios(t *testing.T) {
	cfg, ok, err := steps.ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		if os.Getenv("FEATURES_REQUIRED") == "1" {
			t.Fatal("FEATURES_REQUIRED=1 and PANEL_URL is not set")
		}
		t.Skip("PANEL_URL is not set: the scenarios need a running panel and synth-agent (see features/README.md)")
	}
	suite := godog.TestSuite{
		Name:                "panel",
		ScenarioInitializer: steps.Scenario(cfg),
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    featureFiles(t),
			Strict:   true,
			Tags:     notYetRunnable,
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
}

// notYetRunnable leaves out the scenarios tagged @ждёт-шагов: written as the rule
// (codex, rule 20) before their steps exist. Strict would count an undefined step as
// a failure. godog v0.16 takes the old filter syntax, "~@tag" for "not"
// (internal/tags/tag_filter.go); "not @tag" it does not parse.
const notYetRunnable = "~@ждёт-шагов"

// The filter itself, with no panel: a tagged scenario whose step does not exist is
// left out, an untagged one runs, and the strict run passes.
func TestATaggedScenarioWaitsAndTheRestRuns(t *testing.T) {
	const feature = `# language: ru
Функция: проба фильтра

  @ждёт-шагов
  Сценарий: шагов ещё нет
    Допустим шаг, которого нет нигде

  Сценарий: шаги есть
    Допустим шаг пробы
`
	ran := map[string]int{}
	suite := godog.TestSuite{
		Name: "filter",
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			sc.Step(`^шаг пробы$`, func() error {
				ran["шаги есть"]++
				return nil
			})
		},
		Options: &godog.Options{
			Format:          "progress",
			Output:          io.Discard,
			Strict:          true,
			Tags:            notYetRunnable,
			FeatureContents: []godog.Feature{{Name: "probe.feature", Contents: []byte(feature)}},
		},
	}
	if status := suite.Run(); status != 0 {
		t.Fatalf("status %d: the tagged scenario was run or the untagged one failed", status)
	}
	if ran["шаги есть"] != 1 {
		t.Fatalf("the untagged scenario ran %d times", ran["шаги есть"])
	}

	// And without the filter the same run fails on the step that does not exist,
	// so the pass above is the filter's doing.
	suite.Options.Tags = ""
	if status := suite.Run(); status == 0 {
		t.Fatal("without the filter the undefined step should fail a strict run")
	}
}
