package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime caller unavailable")
	}
	root := filepath.Dir(file)
	for range 7 {
		root = filepath.Dir(root)
	}
	return root
}

func TestGenerateAssetsByteParity(t *testing.T) {
	root := repoRoot(t)
	output := t.TempDir()
	if err := generate(root, output); err != nil {
		t.Fatal(err)
	}
	names := []string{"page.css", "qr.js", "QR-LICENSE.txt", "client-en.js", "client-ru.js", "registry.json"}
	for _, name := range names {
		got, err := os.ReadFile(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", name))
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(got)) != fmt.Sprintf("%x", sha256.Sum256(want)) {
			t.Errorf("%s differs from committed asset", name)
		}
	}
}
