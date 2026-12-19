package main

import (
	"os"
	"path/filepath"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate/gen"
)

func main() {
	root := filepath.Join("..", "..", "..", "..", "..")
	source := os.Getenv("CORE_CATALOG_SOURCE")
	if source == "" {
		source = filepath.Join(root, "packages", "shared", "src", "core-versions.catalog.json")
	}
	output := os.Getenv("CORE_GATE_OUTPUT")
	if output == "" {
		output = "core_gate_manifest.json"
	}
	if err := gen.GenerateGate(source, output); err != nil {
		panic(err)
	}
}
