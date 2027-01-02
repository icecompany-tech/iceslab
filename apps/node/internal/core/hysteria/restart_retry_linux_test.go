//go:build linux

package hysteria

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func TestRetryUnchangedHysteriaAfterRestartFailure(t *testing.T) {
	refused := errors.New("synthetic restart refusal")
	for _, mode := range []string{"inbound", "cascade", "remove cascade", "initial"} {
		t.Run(mode, func(t *testing.T) {
			attempts := 0
			fail := false
			a := New(Config{ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), BinaryPath: "/fixture/hysteria", ServiceUnit: "fixture.service", ACMEEmail: "ops@example.test",
				RunCmd: func(_ context.Context, name string, args ...string) error {
					if name != "systemctl" || len(args) != 2 || args[0] != "restart" || args[1] != "fixture.service" {
						t.Fatal("unexpected command")
					}
					attempts++
					if fail {
						return refused
					}
					return nil
				}}, slog.New(slog.DiscardHandler))
			ib := []byte(`{"hostname":"hy.example.test"}`)
			if mode != "initial" {
				if err := a.ApplyInbound(443, ib); err != nil {
					t.Fatal("initial render")
				}
			}
			if mode == "remove cascade" {
				if err := a.ApplyCascade(handoffJSON(t, goldenHandoff)); err != nil {
					t.Fatal("initial cascade")
				}

			}
			before := attempts
			push := func() error {
				if mode == "remove cascade" {
					return a.ApplyCascade(nil)
				}
				if mode == "cascade" {
					return a.ApplyCascade([]byte(`{"port":1788,"username":"test","password":"fixture"}`))
				}
				return a.ApplyInbound(9443, ib)
			}
			fail = true

			for i := before + 1; i <= before+2; i++ {
				if err := push(); !errors.Is(err, refused) || attempts != i {
					t.Fatalf("attempt %d did not retry restart, calls=%d", i, attempts)
				}
				if _, err := os.Lstat(a.cfg.ConfigPath); !os.IsNotExist(err) {
					t.Fatal("refused configuration could start at boot")
				}
			}
			fail = false
			for range 2 {
				if err := push(); err != nil || attempts != before+3 {
					t.Fatal("successful restart not confirmed exactly once")
				}
			}
		})
	}
}
