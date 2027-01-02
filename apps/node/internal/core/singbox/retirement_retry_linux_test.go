//go:build linux

package singbox

import (
	"os"
	"testing"
)

// Losing one binding must never acknowledge the old drawing on a retry,
// even when every surviving inbound is byte-for-byte unchanged.
func TestRetirementRetriesSingBoxWithoutOldListener(t *testing.T) {
	for _, mode := range []string{"check", "start"} {
		t.Run(mode, func(t *testing.T) {
			a, starts := countingAdapter(t)
			if err := a.ApplyIdentifiedInbound("removed", 9444, []byte(`{"serverName":"b.example.test"}`)); err != nil {
				t.Fatal("second binding not accepted")
			}
			waitStarts(t, starts, 2)
			bin := a.cfg.BinaryPath
			good, err := os.ReadFile(bin)
			if err != nil {
				t.Fatal(err)
			}
			old := a.proc
			if old == nil || !old.Running() {
				t.Fatal("expected a running fixture")
			}
			// Refuse check, or pass it and revoke execution before run.
			fail := "#!/bin/sh\nexit 1\n"
			if mode == "start" {
				fail = "#!/bin/sh\n[ \"$1\" = check ] || exit 1\nchmod 0600 \"$0\"\n"
			}
			for attempt := 1; attempt <= 2; attempt++ {
				if err := os.WriteFile(bin, []byte(fail), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(bin, 0700); err != nil {
					t.Fatal(err)
				}
				a.ScopePush([]string{""})
				if err := a.RetainInbounds([]string{""}); err == nil {
					t.Fatalf("attempt %d acknowledged unconfirmed removal", attempt)
				}
				if old.Running() || a.proc != nil || a.Healthy() {
					t.Errorf("attempt %d retained the retired process", attempt)
				}
			}
			if err := os.WriteFile(bin, good, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(bin, 0700); err != nil {
				t.Fatal(err)
			}
			a.ScopePush([]string{""})
			if err := a.RetainInbounds([]string{""}); err != nil {
				t.Fatal("retry failed")
			}
			waitStarts(t, starts, 3)
			if !a.Healthy() || len(a.inbounds) != 1 || a.inbounds[""].ListenPort != 9443 {
				t.Fatal("surviving binding did not return alone")
			}
			proc := a.proc
			if err := a.RetainInbounds([]string{""}); err != nil || a.proc != proc {
				t.Fatal("confirmed removal repeated")
			}
		})
	}
}
