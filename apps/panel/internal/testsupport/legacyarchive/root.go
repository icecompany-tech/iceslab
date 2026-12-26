package legacyarchive

import (
	"os"
	"path/filepath"
	"strings"
)

// Root returns the explicitly selected archived legacy checkout used by tests
// that compare against the retired Fastify implementation. It intentionally
// never falls back to a path relative to the working tree.
type testingTB interface {
	Helper()
	Skip(args ...any)
	Fatalf(format string, args ...any)
}

func Root(t testingTB) string {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("ICESLAB_BACKEND"))
	if raw == "" {
		t.Skip("requires ICESLAB_BACKEND pointing to an extracted archived build")
	}
	if !filepath.IsAbs(raw) {
		t.Fatalf("ICESLAB_BACKEND must be absolute")
	}
	root, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("resolve ICESLAB_BACKEND: %v", err)
	}
	for _, rel := range []string{"package.json"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("archived build is missing %s: %v", rel, err)
		}
	}
	return root
}

func Path(t testingTB, parts ...string) string {
	t.Helper()
	return filepath.Join(append([]string{Root(t)}, parts...)...)
}
