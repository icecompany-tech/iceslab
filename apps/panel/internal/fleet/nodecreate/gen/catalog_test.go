package gen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sourcePath(t *testing.T) string {
	t.Helper()
	return filepath.Join("..", "..", "..", "..", "..", "..", "packages", "shared", "src", "core-versions.catalog.json")
}

func TestRenderMatchesRuntimeManifest(t *testing.T) {
	source, err := os.ReadFile(sourcePath(t))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "builtins.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	if normalizeLF(got) != normalizeLF(want) {
		t.Fatalf("runtime manifest drifted from source projection")
	}
}

func TestRenderRejectsInvalidCatalog(t *testing.T) {
	source, err := os.ReadFile(sourcePath(t))
	if err != nil {
		t.Fatal(err)
	}
	base := normalizeLF(source)
	replace := func(needle, replacement string) string {
		t.Helper()
		mutated := strings.Replace(base, needle, replacement, 1)
		if mutated == base {
			t.Fatalf("test fixture did not contain %q", needle)
		}
		return mutated
	}
	tests := map[string]string{
		"malformed":           "{",
		"duplicate component": `{"xray":{},"xray":{}}`,
		"missing component":   strings.Replace(base, `  "caddy-naive": {`, `  "not-a-component": {`, 1),
		"null entry":          replace(`  "xray": {`, `  "xray": null,`),
		"null reportedBy":     replace("    \"reportedBy\": {\n      \"engine\": \"xray\",\n      \"field\": \"version\"\n    },", "    \"reportedBy\": null,"),
		"null releases":       replace(`    "releases": [],`, `    "releases": null,`),
		"null knownBad":       replace(`    "knownBad": []`, `    "knownBad": null`),
		"missing required":    replace("    \"knownBad\": []\n  }\n}\n", "  }\n}\n"),
		"empty version":       replace(`      "version": "26.3.27",`, `      "version": "",`),
		"unknown pin":         replace(`    "pinned": "26.3.27",`, `    "pinned": "9.9.9",`),
		"wrong reporter":      replace(`      "field": "version"`, `      "field": "toolsVersion"`),
		"bad checksum":        replace(`            "sha256": "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae"`, `            "sha256": ""`),
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Render([]byte(input)); err == nil {
				t.Fatal("Render accepted invalid catalogue")
			}
		})
	}
}

func TestRenderGateMatchesManifest(t *testing.T) {
	source, err := os.ReadFile(sourcePath(t))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", "apps", "panel", "internal", "fleet", "contract", "core_gate_manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := RenderGate(source)
	if err != nil {
		t.Fatal(err)
	}
	if normalizeLF(got) != normalizeLF(want) {
		t.Fatalf("gate manifest drifted from source projection")
	}
	if _, err := RenderGate([]byte("{")); err == nil {
		t.Fatal("RenderGate accepted malformed catalogue")
	}
}

func normalizeLF(data []byte) string {
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
}
