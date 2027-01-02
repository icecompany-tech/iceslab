//go:build linux

package hysteria

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// The installed unit uses ConditionPathExists on ConfigPath. A successful
// systemctl stop by itself cannot prevent the next boot from serving it.
func TestIdleRetiresManagedBootConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	stops := 0
	config := Config{ConfigPath: path, BinaryPath: "/fixture/hysteria", ServiceUnit: "fixture.service", ACMEEmail: "ops@example.test",
		RunCmd: func(_ context.Context, name string, args ...string) error {
			if name != "systemctl" || len(args) != 2 || args[1] != "fixture.service" {
				t.Fatal("unexpected command")
			}
			switch args[0] {
			case "stop":
				stops++
			case "restart":
				if _, err := os.Stat(path); err != nil {
					t.Fatal("missing active config")
				}
			default:
				t.Fatal("unexpected operation")
			}
			return nil
		}}
	newCore := func() *Adapter { return New(config, slog.New(slog.DiscardHandler)) }
	ib := json.RawMessage(`{"hostname":"hy.example.test"}`)
	a := newCore()
	for i := 1; i <= 2; i++ {
		if err := a.ApplyInbound(443, ib); err != nil {
			t.Fatal("render")
		}
		if i == 2 {
			a = newCore()
		}
		if err := a.Idle(t.Context()); err != nil || stops != i {
			t.Fatal("unit stop failed")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("systemd could relaunch retired config")
		}
	}
	// Legacy YAML has no reliable ownership stamp. Even if it looks
	// exactly like a generated config, fail before touching the service.
	manual := []byte("listen: :443\n\nauth:\n  type: http\n  http:\n    url: http://127.0.0.1:9000/auth\n")
	if err := os.WriteFile(path, manual, 0600); err != nil {
		t.Fatal(err)
	}
	if err := newCore().Idle(t.Context()); err == nil || stops != 2 {
		t.Fatal("unmarked YAML stopped or accepted")
	}
	if saved, err := os.ReadFile(path); err != nil || string(saved) != string(manual) {
		t.Fatal("manual config changed")
	}
	target := filepath.Join(dir, "manual.yaml")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := newCore().Idle(t.Context()); err == nil || stops != 2 {
		t.Fatal("symlink stopped or accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	config.BinaryPath = ""
	before := stops
	if err := newCore().Idle(t.Context()); err != nil || stops != before+1 {
		t.Fatal("callback-only unit was not stopped")
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := newCore().Idle(t.Context()); err == nil {
		t.Fatal("unsafe path was acknowledged")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatal("unrelated directory changed")
	}
}
