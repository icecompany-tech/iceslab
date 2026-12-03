// Command iceslab is the panel's one binary; the role is chosen at start.
// `api` is the edge in front of the old backend; `sub` holds the subscription
// snapshot (01-target.md, roles).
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
	if len(args) != 1 || (args[0] != "api" && args[0] != "sub") {
		return fmt.Errorf("usage: iceslab api | iceslab sub")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if args[0] == "sub" {
		cfg, err := settings.SubFromEnv(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		if err := app.RunSub(ctx, cfg, version, logger); err != nil {
			return fmt.Errorf("sub: %w", err)
		}
		return nil
	}
	cfg, err := settings.FromEnv(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if err := app.RunAPI(ctx, cfg, version, logger); err != nil {
		return fmt.Errorf("api: %w", err)
	}
	return nil
}
