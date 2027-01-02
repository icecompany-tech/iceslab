// Command iceslab runs the operator API, background workers and subscriptions.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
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

func renderArgs(args []string) (mirror.ClientRequest, error) {
	var r mirror.ClientRequest
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if args[0] != "auto" {
			r.Format = args[0]
		}
		args = args[1:]
	}
	fs := flag.NewFlagSet("sub render", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&r.Client, "client", "", "client path segment")
	fs.StringVar(&r.Accept, "accept", "", "Accept header")
	fs.StringVar(&r.UserAgent, "user-agent", "", "User-Agent header")
	fs.StringVar(&r.Bundle, "bundle", "", "client bundle")
	fs.StringVar(&r.Routing, "routing", "", "routing preset")
	fs.Func("fragment", "Xray fragment setting (0 or 1)", func(value string) error {
		if value != "0" && value != "1" {
			return fmt.Errorf("expected 0 or 1")
		}
		enabled := value == "1"
		r.Fragment = &enabled
		return nil
	})
	fs.Func("node", "single-server endpoint ID or label", func(s string) error { r.Node = &s; return nil })
	fs.Func("template", "explicit template name", func(s string) error { r.Template = &s; return nil })
	if err := fs.Parse(args); err != nil {
		return r, fmt.Errorf("sub render: %w", err)
	}
	if fs.NArg() != 0 {
		return r, fmt.Errorf("sub render: unexpected positional argument")
	}
	return r, nil
}

func run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if len(args) > 0 {
		switch args[0] {
		case "api", "api-stand":
			if len(args) > 1 && args[1] == "openapi" {
				return exportOperatorOpenAPI(args[2:])
			}
			return runAPIStand(ctx, args[1:], logger)
		case "awg-device-leases":
			if len(args) != 5 || (args[1] != "enable" && args[1] != "verify") {
				return fmt.Errorf("usage: iceslab awg-device-leases <verify|enable> <node-id> <profile-id> <binding-id>")
			}
			cfg, err := settings.AWGOwnerFromEnv(os.LookupEnv)
			if err != nil {
				return fmt.Errorf("AWG owner settings required")
			}
			if args[2] != cfg.NodeID.String() || args[3] != cfg.ProfileID.String() || args[4] != cfg.BindingID.String() {
				return fmt.Errorf("AWG lease target must match the configured owner scope")
			}
			if err := app.ConfigureAWGDeviceLeases(ctx, cfg, args[1] == "enable"); err != nil {
				return fmt.Errorf("configure AWG device leases: %w", err)
			}
			_, err = fmt.Fprintln(os.Stdout, "AWG v3 binding enrolled")
			if err != nil {
				return fmt.Errorf("write AWG lease confirmation: %w", err)
			}
			return nil
		case "awg-port-lookup":
			if len(args) != 1 {
				return fmt.Errorf("usage: iceslab awg-port-lookup")
			}
			if err := app.RunAWGPortLookup(ctx, os.LookupEnv); err != nil {
				return fmt.Errorf("run AWG port lookup: %w", err)
			}
			return nil
		case "awg-owner":
			if len(args) != 1 {
				return fmt.Errorf("usage: iceslab awg-owner")
			}
			if err := app.RunAWGOwner(ctx, os.LookupEnv); err != nil {
				return fmt.Errorf("awg-owner: %w", err)
			}
			return nil
		case "user-update-stand":
			return runUserUpdateStand(ctx, args[1:], logger)
		case "worker":
			if len(args) != 2 {
				return fmt.Errorf("%s", workerUsage)
			}
			return runWorker(ctx, args[1], logger)
		case "memberships":
			return runMembership(ctx, args, os.Stdout, logger)
		}
	}
	renderSub := len(args) >= 2 && args[0] == "sub" && args[1] == "render"
	var request mirror.ClientRequest
	if renderSub {
		var err error
		request, err = renderArgs(args[2:])
		if err != nil {
			return err
		}
	}
	if !renderSub && (len(args) != 1 || args[0] != "sub") {
		return fmt.Errorf("usage: iceslab api [migrate [directory] | migrate-public [directory] | verify-public [directory] | first-admin username | openapi [path]] | iceslab awg-owner | iceslab awg-port-lookup | iceslab awg-device-leases <verify|enable> <node-id> <profile-id> <binding-id> | iceslab worker <role> | iceslab sub [render [auto|format] [options] (token from stdin)]")
	}
	cfg, err := settings.SubFromEnv(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	if renderSub {
		if err := app.RenderClientRequest(ctx, cfg, request, os.Stdin, os.Stdout, logger); err != nil {
			return fmt.Errorf("render subscription: %w", err)
		}
		return nil
	}
	if err := app.RunSub(ctx, cfg, version, slog.New(slog.NewJSONHandler(os.Stdout, nil))); err != nil {
		return fmt.Errorf("sub: %w", err)
	}
	return nil
}
