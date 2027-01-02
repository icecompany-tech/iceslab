package templates

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates/gen"
)

func TestGeneratedDefaultsStayByteStable(t *testing.T) {
	generated, err := gen.RenderDefaults()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("defaults.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(generated, want) {
		t.Fatal("defaults.go differs from the deterministic Go generator; run go generate")
	}
}
