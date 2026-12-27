package amneziawg

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestAWGCommandOutputPrivacy(t *testing.T) {
	const (
		marker   = "synthetic-awg-secret-do-not-log"
		strip    = "awg-quick strip"
		syncconf = "awg syncconf"
		restart  = "systemctl restart"
		up       = "awg-quick up"
		down     = "awg-quick down"
	)
	previous := interfaceExists
	interfaceExists = func(string) bool { return true }
	t.Cleanup(func() { interfaceExists = previous })

	syncOnly := func(a *Adapter, ctx context.Context) error {
		a.restartMu.Lock()
		defer a.restartMu.Unlock()
		return a.syncconf(ctx, "awg0")
	}
	reload := func(a *Adapter, ctx context.Context) error {
		a.restartMu.Lock()
		defer a.restartMu.Unlock()
		return a.restartInterfaceFrom(ctx, a.cfg.Inbound, nil, nil)
	}
	for _, tc := range []struct {
		name   string
		run    func(*Adapter, context.Context) error
		fails  []string
		calls  []string
		failed bool
	}{
		{"strip error", syncOnly, []string{strip}, []string{strip}, true},
		{"syncconf error", syncOnly, []string{syncconf}, []string{strip, syncconf}, true},
		{"strip warning before successful fallback", (*Adapter).syncConfigState, []string{strip}, []string{strip, restart}, false},
		{"syncconf warning and systemctl error", (*Adapter).syncConfigState, []string{syncconf, restart}, []string{strip, syncconf, restart}, true},
		{"startup up error", (*Adapter).Start, []string{up}, []string{up}, true},
		{"shutdown down warning", (*Adapter).Stop, []string{down}, []string{down}, false},
		{"reload down warning and up error", reload, []string{down, up}, []string{down, up}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			fake := &fakeCLI{handler: func(name string, args []string) ([]byte, error) {
				if len(args) == 0 {
					t.Fatal("unexpected AWG invocation without a command")
				}
				step := name + " " + args[0]
				calls = append(calls, step)
				if slices.Contains(tc.fails, step) {
					return []byte("command output: " + marker), errors.New("execution error: " + marker)
				}
				if step == strip {
					return []byte("[Interface]\n"), nil
				}
				return nil, nil
			}}
			a, _ := newManagedAdapter(t, fake)
			a.legacyDropped = true
			var journal bytes.Buffer
			a.logger = slog.New(slog.NewTextHandler(&journal, nil))
			err := tc.run(a, t.Context())
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("command sequence = %v, want %v", calls, tc.calls)
			}
			if (err != nil) != tc.failed {
				t.Fatal("command failure did not have the expected result")
			}
			if awgCommandErrorContains(err, marker) {
				t.Error("command secret exposed by the returned error or its cause")
			}
			if bytes.Contains(journal.Bytes(), []byte(marker)) {
				t.Error("command secret exposed in the journal")
			}
		})
	}
}

func awgCommandErrorContains(err error, marker string) bool {
	if err == nil {
		return false
	}
	if strings.Contains(err.Error(), marker) {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), func(cause error) bool {
			return awgCommandErrorContains(cause, marker)
		})
	}
	return awgCommandErrorContains(errors.Unwrap(err), marker)
}
