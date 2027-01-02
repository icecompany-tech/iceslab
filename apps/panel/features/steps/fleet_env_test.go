package steps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeatureProcessEnvUsesScenarioTempDirectory(t *testing.T) {
	dir := t.TempDir()
	env := featureProcessEnv(dir)
	for _, key := range []string{"TEMP", "TMP", "TMPDIR"} {
		var values []string
		for _, entry := range env {
			name, value, ok := strings.Cut(entry, "=")
			if ok && strings.EqualFold(name, key) {
				values = append(values, value)
			}
		}
		if len(values) != 1 || values[0] != dir || !filepath.IsAbs(values[0]) {
			t.Fatalf("%s=%v, want one absolute scenario directory", key, values)
		}
	}
	if got := os.Getenv("TEMP"); got == dir {
		t.Fatal("test unexpectedly changed the parent process environment")
	}
}
