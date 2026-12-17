package main

import (
	"os"
	"path/filepath"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate/gen"
)

func main() {
	root := filepath.Join("..", "..", "..", "..", "..")
	source := os.Getenv("NODE_CORE_CATALOG_SOURCE")
	if source == "" {
		source = filepath.Join(root, "packages", "shared", "src", "core-versions.catalog.json")
	}
	output := os.Getenv("NODE_CORE_CATALOG_OUTPUT")
	if output == "" {
		output = "builtins.json"
	}
	if err := gen.Generate(source, output); err != nil {
		panic(err)
	}
}
