//go:build linux

package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/geo"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	"github.com/icecompany-tech/iceslab/apps/node/internal/server"
)

// TestFirstInstallXrayAgent runs only inside test-go-first-install.sh --xray.
// The isolated harness owns a fresh Xray-only namespace and directory. Its
// absence check is local to that fixture. Only the separate --xray-unconfirmed
// run exercises the installed agent's systemd/AWG proof requirement.
func TestFirstInstallXrayAgent(t *testing.T) {
	if os.Getenv("ICESLAB_FIRST_XRAY") != "1" {
		t.Skip("requires first-install namespace")
	}
	home, err := os.Getwd()
	if err != nil || os.Geteuid() == 0 || home != os.Getenv("HOME") || os.Getenv("PATH") != filepath.Join(home, "empty") {
		t.Fatal("invalid first-install work directory")
	}
	dir, err := os.Stat(home)
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 {
		t.Fatal("expected a private directory")
	}
	checkScope := func() bool {
		interfaces, err := net.Interfaces()
		if err != nil || len(interfaces) != 1 || interfaces[0].Name != "lo" || interfaces[0].Flags&net.FlagLoopback == 0 {
			return false
		}
		ns, err := os.Readlink("/proc/self/ns/net")
		return err == nil && os.Getenv("I1_PARENT_NET") != "" && ns != os.Getenv("I1_PARENT_NET")
	}
	if !checkScope() {
		t.Fatal("isolated loopback required")
	}
	p, err := payload.Decode(os.Getenv("NODE_PAYLOAD"))
	if err != nil || p.PanelClientFingerprint == "" {
		t.Fatal("expected a pinned test payload")
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	a := xray.New(xray.Config{
		BinaryPath: os.Getenv("XRAY_BINARY"),
		ConfigPath: filepath.Join(home, "server.json"),
		Inbound:    xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: 25083},
	}, log)
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("unexpected core")
	}
	store := filepath.Join(home, "inbounds.json")
	srv, err := server.New(server.Config{
		Host: "127.0.0.1", Port: "20000", Payload: p, Logger: log,
		Adapters: []core.CoreAdapter{a}, AWGAbsent: checkScope,
		InboundsStorePath: store, Geo: geo.NewStore(filepath.Join(home, "geo")),
		ResolverProbe: server.SystemResolverProbe, AgentVersion: "i1-local",
	})
	if err != nil {
		t.Fatal("node setup failed")
	}
	ctx, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer cancel()
	if err := server.StartStoredAdapter(ctx, a, store, log); err != nil {
		t.Fatal("adapter start failed")
	}
	defer func() {
		if a.Stop(context.Background()) != nil {
			t.Error("Xray shutdown")
		}
	}()
	if err := srv.Run(ctx); err != nil || ctx.Err() == nil {
		t.Fatal("unexpected server shutdown")
	}
}
