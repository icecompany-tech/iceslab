//go:build linux

package ipchecks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

// This is an offline interoperability gate. The script receives synthetic
// observations, never production proof or authority to publish a grant.
func TestIsolatedExamples(t *testing.T) {
	if os.Getenv("ICESLAB_E4_OFFLINE_CHECKS") != "1" {
		t.Skip("opt in on non-root Linux with libseccomp")
	}
	for _, tc := range []struct {
		name, check, field, value, second, state string
		want                                     Status
		reason                                   ReasonCode
		expected                                 string
	}{
		{"entry", "e4.entry.v1", "marker", "ENTRY_OK", "ENTRY_OK", "ok", StatusPass, ReasonPass, "both_networks"},
		{"entry_mismatch", "e4.entry.v1", "marker", "ENTRY_OK", "wrong", "ok", StatusFail, ReasonFailed, "marker_mismatch"},
		{"nat", "e4.nat_ip.v1", "publicIp", "1.1.1.1", "1.1.1.1", "ok", StatusPass, ReasonPass, "1.1.1.1"},
		{"region", "e4.country.v1", "country", "CH", "CH", "ok", StatusPass, ReasonPass, "CH"},
		{"region_mismatch", "e4.country.v1", "country", "CH", "DE", "ok", StatusFail, ReasonFailed, "CH"},
		{"marker", "e4.gemini.v1", "marker", "GEMINI_OK", "GEMINI_OK", "ok", StatusPass, ReasonPass, "GEMINI_OK"},
		{"captcha", "e4.gemini.v1", "marker", "GEMINI_OK", "GEMINI_OK", "captcha", StatusUnknown, ReasonCAPTCHA, ""},
		{"observer_timeout", "e4.nat_ip.v1", "publicIp", "1.1.1.1", "1.1.1.1", "timeout", StatusUnknown, ReasonTimeout, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs, err := json.Marshal([]map[string]any{
				{"network": "network_a", "controlled": true, "status": "ok", "httpStatus": 200, tc.field: tc.value},
				{"network": "network_b", "controlled": true, "status": tc.state, "httpStatus": 200, tc.field: tc.second},
			})
			if err != nil {
				t.Fatal(err)
			}
			def := testDefinition()
			def.Check, def.Version = tc.check, 2
			if tc.check == "e4.entry.v1" {
				def.Mode = "ingress"
			}
			def.Params = []Parameter{{Name: "observations", Kind: ParameterString, String: string(obs)}, {Name: "expectedCountry", Kind: ParameterString, String: "CH"}}
			d := mustVersionedDefinitionFrom(t, def)
			in, err := ScriptInput(d)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), d.Timeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-ISB", "../../../../../scripts/ops/e4-checks/offline_linux.py", d.Check)
			cmd.Env = []string{"LC_ALL=C.UTF-8"}
			cmd.Stdin = bytes.NewReader(in)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			run := ScriptExecution{RunID: "offline-" + tc.name, StartedAt: time.Now()}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			out, readErr := io.ReadAll(io.LimitReader(stdout, maxScriptOutput+1))
			if readErr != nil || len(out) > maxScriptOutput {
				cancel()
			}
			err = cmd.Wait()
			run.FinishedAt = time.Now()
			if err != nil || readErr != nil || ctx.Err() != nil || len(out) > maxScriptOutput {
				t.Fatalf("isolated example failed: %v", err)
			}
			got := ReadScriptResult(d, ParameterString, run, bytes.NewReader(out))
			if got.Status != tc.want || got.Reason != tc.reason || got.Value != tc.expected {
				t.Fatalf("status=%s reason=%s", got.Status, got.Reason)
			}
			sample := validRun(t, d)
			sample.Result = got
			sample.Evidence = ObserverEvidence{}
			sample.Now = run.FinishedAt
			if a, err := Assess(sample); err != nil || a.Status != StatusUnknown {
				t.Fatal("script alone cannot certify the network")
			}
		})
	}
}
