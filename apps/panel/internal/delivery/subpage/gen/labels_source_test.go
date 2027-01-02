package gen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectLabelsUsesNeutralSourceForBothLocales(t *testing.T) {
	root := repoRoot(t)
	source, err := ReadLabelSource(filepath.Join(root, "packages", "shared", "src", "subpage", "subpage-labels.json"))
	if err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectLabels(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "ru"} {
		t.Run(lang, func(t *testing.T) {
			labels, ok := projected[lang]
			if !ok {
				t.Fatalf("missing locale %q", lang)
			}
			stopped, ok := labels["stoppedCard"].(map[string]any)
			if !ok {
				t.Fatal("stoppedCard is not an object")
			}
			if _, ok := stopped["volume"]; ok {
				t.Fatal("function volume must not be serialized")
			}
			if _, ok := stopped["volumeTemplate"]; ok {
				t.Fatal("neutral helper volumeTemplate must not leak into projection")
			}
			protocolsEmpty, ok := labels["protocolsEmpty"].(string)
			if !ok || !strings.Contains(protocolsEmpty, "__PROTOCOLS__") {
				t.Fatalf("protocolsEmpty marker was not preserved: %q", protocolsEmpty)
			}
			if _, ok := labels["protocolsEmptyTemplate"]; ok {
				t.Fatal("neutral helper protocolsEmptyTemplate must not leak into projection")
			}
		})
	}
}
func TestPageScriptLocaleComesFromProjectedLabels(t *testing.T) {
	root := repoRoot(t)
	labels, err := ReadLabelSource(filepath.Join(root, "packages", "shared", "src", "subpage", "subpage-labels.json"))
	if err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectLabels(labels)
	if err != nil {
		t.Fatal(err)
	}
	source, err := ReadPageScript(filepath.Join(root, "packages", "shared", "src", "subpage", "page-script.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lang  string
		asset string
	}{
		{lang: "en", asset: "client-en.js"},
		{lang: "ru", asset: "client-ru.js"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			locale, err := PageScriptLocaleFromLabels(projected[tc.lang])
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := RenderPageScript(source, locale, "__SUBPAGE_URL__")
			if err != nil {
				t.Fatal(err)
			}
			asset, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", tc.asset))
			if err != nil {
				t.Fatal(err)
			}
			if rendered != string(asset) {
				t.Fatalf("Go %s pageScript differs from committed asset: generated=%d asset=%d", tc.lang, len(rendered), len(asset))
			}
		})
	}
}

func TestProjectLabelsRejectsMissingFunctionTemplates(t *testing.T) {
	_, err := ProjectLabels(map[string]map[string]any{
		"en": {"stoppedCard": map[string]any{}},
	})
	if err == nil || !strings.Contains(err.Error(), "protocolsEmptyTemplate") {
		t.Fatalf("expected missing template error, got %v", err)
	}
}
