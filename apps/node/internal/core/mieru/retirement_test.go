package mieru

import (
	"context"
	"errors"
	"log/slog"
	"testing"
)

type retirementMita struct {
	running  bool
	calls    int
	refusals int
	stopErr  error
}

func (m *retirementMita) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	switch args[0] {
	case "start":
		m.running = true
	case "stop":
		m.calls++
		if m.calls <= m.refusals {
			return nil, m.stopErr
		}
		m.running = false
	}
	return nil, nil
}

func newRetirementAdapter(refusals int) (*Adapter, *retirementMita) {
	mita := &retirementMita{refusals: refusals, stopErr: errors.New("synthetic stop refusal")}
	// Exercise the command lifecycle independently of config file persistence.
	return New(Config{BinaryPath: "synthetic-mita", RunCmd: mita.run}, slog.New(slog.DiscardHandler)), mita
}

func TestMitaRetirementRetriesUntilStopped(t *testing.T) {
	for _, tc := range []struct {
		name        string
		withInbound bool
		scopeFirst  bool
		steps       [4]string
	}{
		{
			name:  "inherited_proxy_idle",
			steps: [4]string{"idle", "idle", "idle", "idle"},
		},
		{
			name:        "last_inbound_retain",
			withInbound: true,
			steps:       [4]string{"retain", "retain", "retain", "retain"},
		},
		{
			name:        "scoped_last_inbound_idle_then_retain",
			withInbound: true,
			scopeFirst:  true,
			steps:       [4]string{"idle", "retain", "idle", "retain"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, mita := newRetirementAdapter(2)
			if tc.withInbound {
				withUser(t, a)
				if err := a.ApplyIdentifiedInbound("last", 27011, mtu1400); err != nil || !mita.running {
					t.Fatal("could not prepare a serving synthetic inbound")
				}
			} else {
				// Simulate a proxy left serving by the previous agent.
				mita.running = true
			}
			if tc.scopeFirst {
				a.ScopePush(nil)
			}
			operations := map[string]func() error{
				"idle":   func() error { return a.Idle(t.Context()) },
				"retain": func() error { return a.RetainInbounds(nil) },
			}
			for i, step := range tc.steps {
				err := operations[step]()
				if i < 2 {
					if !errors.Is(err, mita.stopErr) || mita.calls != i+1 || !mita.running || a.Provisioned() {
						t.Fatalf("%s attempt %d did not report the unconfirmed stop (stop calls: %d)", step, i+1, mita.calls)
					}
					continue
				}
				if err != nil || mita.calls != 3 || mita.running || a.Provisioned() {
					t.Fatalf("%s attempt %d did not confirm or preserve retirement (stop calls: %d)", step, i+1, mita.calls)
				}
			}
		})
	}
}

// An apply after a failed retirement must still stop the old proxy before
// acknowledging a new binding that is configured to wait for its first user.
func TestMitaNoUserPushRetriesUnconfirmedRetirement(t *testing.T) {
	a, mita := newRetirementAdapter(1)
	mita.running = true
	if err := a.Idle(t.Context()); !errors.Is(err, mita.stopErr) || !mita.running {
		t.Fatal("first stop must leave the simulated proxy running")
	}
	if err := a.ApplyIdentifiedInbound("new", 27011, mtu1400); err != nil {
		t.Fatal("no-user push did not confirm the proxy was stopped")
	}
	if mita.calls != 2 || mita.running || a.Waiting() == "" {
		t.Fatal("no-user push acknowledged a still-running proxy")
	}
}
