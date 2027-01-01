package hysteria

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
)

func TestIdleRetriesUnconfirmedUnitStop(t *testing.T) {
	calls := 0
	refused := errors.New("synthetic stop refused")
	a := New(Config{
		ConfigPath: filepath.Join(t.TempDir(), "no-install", "config.yaml"),
		BinaryPath: "/fixture/hysteria", ServiceUnit: "fixture.service",
		RunCmd: func(_ context.Context, name string, args ...string) error {
			if name != "systemctl" || len(args) != 2 || args[0] != "stop" || args[1] != "fixture.service" {
				t.Fatal("unexpected command")
			}
			calls++
			if calls < 3 {
				return refused
			}
			return nil
		},
	}, slog.New(slog.DiscardHandler))
	// After agent restart the system unit may still be serving. There is
	// no in-memory inbound to distinguish that from a confirmed stop.
	for i := 1; i <= 2; i++ {
		if err := a.Idle(t.Context()); !errors.Is(err, refused) || calls != i {
			t.Fatalf("unconfirmed stop attempt %d was not retried, calls=%d", i, calls)
		}
	}
	for i := 0; i < 2; i++ {
		if err := a.Idle(t.Context()); err != nil || calls != 3 {
			t.Fatalf("stop was not confirmed exactly once, calls=%d", calls)
		}
	}
}
