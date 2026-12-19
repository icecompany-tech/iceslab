package main

import (
	"log"
	"os"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates/gen"
)

func main() {
	source, err := gen.RenderDefaults()
	if err != nil {
		log.Fatal(err)
	}
	path := os.Getenv("GENERATED_DEFAULTS_PATH")
	if path == "" {
		path = "defaults.go"
	}
	if err := os.WriteFile(path, source, 0o644); err != nil {
		log.Fatal(err)
	}
}
