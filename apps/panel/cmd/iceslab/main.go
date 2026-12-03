// Command iceslab is the panel's one binary; the role is chosen at start.
// Only `api` exists so far: the edge in front of the old backend (01-target.md).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// version is set with -X at build time.
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "iceslab:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 || args[0] != "api" {
		return fmt.Errorf("usage: iceslab api")
	}
	cfg, err := settings.FromEnv(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := app.RunAPI(ctx, cfg, version, logger); err != nil {
		return fmt.Errorf("api: %w", err)
	}
	return nil
}
