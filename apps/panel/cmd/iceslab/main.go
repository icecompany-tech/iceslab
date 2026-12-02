// Command iceslab is the panel's one binary; the role is chosen at start.
// `api` is the edge in front of the old backend; `sub` holds the subscription
// snapshot (01-target.md, roles).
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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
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
	renderSub := len(args) >= 2 && args[0] == "sub" && args[1] == "render"
	var request mirror.ClientRequest
	if renderSub {
		var err error
		request, err = renderArgs(args[2:])
		if err != nil {
			return err
		}
	}
	if !renderSub && (len(args) != 1 || (args[0] != "api" && args[0] != "sub")) {
		return fmt.Errorf("usage: iceslab api | iceslab sub | iceslab sub render [auto|format] [--client slug] [--user-agent UA] [--accept MIME] [--template name] [--bundle mode] [--routing preset] [--fragment 0|1] (token from stdin)")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if args[0] == "sub" {
		cfg, err := settings.SubFromEnv(os.LookupEnv)
		if err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		if renderSub {
			return app.RenderClientRequest(ctx, cfg, request, os.Stdin, os.Stdout, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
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
