//go:build linux

package xray

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestRestartSessionsUsesCommittedPersonalSourceDeadline(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stopPastExpiry bool
	}{
		{name: "restart before deadline"},
		{name: "deadline passes during stop", stopPastExpiry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &pickyCore{}
			a, config := pickyAdapter(t, c)
			dir := filepath.Dir(config)
			marker := filepath.Join(dir, "session-lease-ready")
			a.mu.Lock()
			a.cfg.RunCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
				if len(args) >= 2 && args[0] == "api" {
					switch args[1] {
					case "statsonlineiplist":
						return []byte(`{"ips":{"127.0.0.9":1}}`), nil
					case "statsgetallonlineusers":
						return []byte(`{"users":[]}`), nil
					}
				}
				return c.run(ctx, bin, args...)
			}
			a.mu.Unlock()
			if tc.stopPastExpiry {
				const script = `#!/bin/sh
if grep -q '"sendThrough"' "$3"; then
  trap '' TERM
  : >"${3%/*}/session-lease-ready"
fi
exec sleep 60
`
				bin := filepath.Join(dir, "xray-slow-stop-stub")
				if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				a.mu.Lock()
				a.cfg.BinaryPath = bin
				a.mu.Unlock()
			}
			applySourceTestInbounds(t, a)
			deadline := time.Now().Add(2 * time.Second)
			if err := a.addUserOnSourceWithLease(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned, sourceLease{1, deadline}); err != nil {
				t.Fatal(err)
			}
			a.mu.Lock()
			proc, lifetime := a.proc, a.procLifetime
			pid := proc.PID()
			a.sessionTicket = sessionTicket{value: "fixture", pid: pid, until: time.Now().Add(time.Minute)}
			a.mu.Unlock()
			if tc.stopPastExpiry {
				for until := time.Now().Add(time.Second); ; time.Sleep(10 * time.Millisecond) {
					if _, err := os.Stat(marker); err == nil {
						break
					}
					if !time.Now().Before(until) {
						t.Fatal("slow-stop synthetic child did not announce readiness")
					}
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ok, err := a.RestartSessions(ctx, dto.RestartSessions{Ticket: "fixture", Scope: "all-xray-connections",
				Engine: "xray", Email: sourceTestUser.UserID, Address: "127.0.0.9"})
			if tc.stopPastExpiry {
				if ok || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("restart after expired stop returned %v, %v", ok, err)
				}
			} else if err != nil || !ok || proc.PID() == pid || !proc.Running() {
				t.Fatalf("valid restart did not replace the running child: %v, %v", ok, err)
			}
			select {
			case <-lifetime.Done():
			case <-ctx.Done():
				t.Fatal("the original lifetime did not expire")
			}
			for until := time.Now().Add(time.Second); proc.Running() && time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			}
			if proc.Running() || proc.PID() != 0 {
				t.Fatal("the manual restart left a child alive beyond the personal source deadline")
			}
		})
	}
}
