//go:build linux

package hysteria

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

func TestIdleRefusesUnmanagedRunningSpawn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manual.yaml")
	manual := []byte("# operator-owned fixture\nlisten: :443\n")
	if err := os.WriteFile(path, manual, 0600); err != nil {
		t.Fatal("cannot write fixture YAML")
	}
	original, err := os.Lstat(path)
	if err != nil {
		t.Fatal("cannot identify fixture YAML")
	}
	stub := filepath.Join(dir, "sleep.sh")
	if err := os.WriteFile(stub, []byte("exec /bin/sleep 60\n"), 0600); err != nil {
		t.Fatal("cannot write inert subprocess fixture")
	}

	logger := slog.New(slog.DiscardHandler)
	blocked := errors.New("unexpected release command in spawn fixture")
	a := New(Config{
		BinaryPath: stub, ConfigPath: path,
		RunCmd: func(context.Context, string, ...string) error {
			t.Error("spawn retirement called an external adapter command")
			return blocked
		},
		CmdOutput: func(context.Context, string, ...string) ([]byte, error) {
			t.Error("spawn retirement probed an external adapter command")
			return nil, blocked
		},
	}, logger)
	// Do not call Adapter.Start: it would open the auth callback. This child
	// is created by the fixture and only its own process group may be stopped.
	proc := subprocess.New(subprocess.Config{
		Name: "hysteria-idle-fixture", Binary: "/bin/sh", Args: []string{stub}, Logger: logger,
	})
	t.Cleanup(func() {
		if err := proc.Stop(context.Background()); err != nil {
			t.Error("could not stop the inert subprocess fixture")
		}
	})
	a.proc = proc
	if err := proc.Start(t.Context()); err != nil || !proc.Running() {
		t.Fatal("inert subprocess fixture did not start")
	}
	pid := proc.PID()

	checkManual := func() {
		t.Helper()
		current, err := os.Lstat(path)
		if err != nil || !os.SameFile(original, current) || current.Mode() != original.Mode() ||
			!current.ModTime().Equal(original.ModTime()) {
			t.Error("manual YAML was replaced or modified")
			return
		}
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, manual) {
			t.Error("manual YAML contents changed")
		}
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := a.Idle(t.Context()); err == nil {
			t.Errorf("Idle attempt %d acknowledged a live unmanaged subprocess", attempt)
		}
		if a.proc != proc || !proc.Running() || proc.PID() != pid || a.callbackSrv != nil {
			t.Errorf("Idle attempt %d disturbed the subprocess fixture", attempt)
		}
		checkManual()
	}
	if err := a.Stop(t.Context()); err != nil || a.proc != nil || proc.Running() {
		t.Error("explicit adapter Stop did not stop the fixture subprocess")
	}
	checkManual()
}
