package main

import (
	"fmt"
	"os"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
)

func exportOperatorOpenAPI(args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("usage: iceslab api-stand openapi [path]")
	}
	doc, err := app.OperatorOpenAPI(version)
	if err != nil {
		return fmt.Errorf("generate operator OpenAPI: %w", err)
	}
	if len(args) == 0 || args[0] == "-" {
		if _, err := os.Stdout.Write(doc); err != nil {
			return fmt.Errorf("print operator OpenAPI: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(args[0], doc, 0o644); err != nil {
		return fmt.Errorf("write operator OpenAPI: %w", err)
	}
	return nil
}
