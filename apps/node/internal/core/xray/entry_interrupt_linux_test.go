//go:build linux

package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func newInterruptFixture(t *testing.T, owner string) (*Adapter, *fakeCore, *CascadeFragments) {
	t.Helper()
	core := &fakeCore{}
	a, _ := validatingAdapter(t, core)
	if err := a.ApplyInbound(443, inboundWire(t, "aaaaaaaa-1111-4000-8000-000000000001", 443)); err != nil {
		t.Fatal(err)
	}
	const grant = `{"type":"field","vlessRoute":"5889","outboundTag":"cascade-link-out-chain-d1-p23","user":["11111111-1111-4111-8111-111111111111"]}`
	const trap = `{"type":"field","vlessRoute":"1,5889","outboundTag":"blocked"}`
	const plain = `{"type":"field","vlessRoute":"1","outboundTag":"cascade-link-out-chain-d1","user":["11111111-1111-4111-8111-111111111111"]}`
	f := &CascadeFragments{Outbounds: []json.RawMessage{json.RawMessage(`{"tag":"cascade-link-out-chain-d1","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":26001,"users":[{"user":"p0","pass":"test"}]}]}}`), json.RawMessage(`{"tag":"cascade-link-out-chain-d1-p23","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":26001,"users":[{"user":"p23","pass":"test"}]}]}}`)},
		RoutingRules: []json.RawMessage{json.RawMessage(grant), json.RawMessage(plain), json.RawMessage(trap)}}
	if owner != "" {
		a.users[owner] = xrayClient{Email: owner, ID: "22222222-2222-4222-8222-222222222222"}
	}
	a.cascade = f
	if err := a.regenerateAndRestart(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a, core, f
}

func TestProfileTCPFailedRemovalRetries(t *testing.T) {
	const owner = "11111111-1111-4111-8111-111111111111"
	a, _, f := newInterruptFixture(t, owner)
	old := a.proc
	if old == nil || !old.Running() || len(a.profilePaths) != 3 {
		t.Fatal("expected special, hostname and literal paths")
	}
	var path *profilePath
	for _, p := range a.profilePaths {
		path = p
	}
	session := path.current
	if session == nil {
		t.Fatal("missing initial grant")
	}
	// Invalid port rejects both the live preparation and the restart.
	good := f.Outbounds[1]
	f.Outbounds[1] = bytes.Replace(good, []byte("26001"), []byte("26002"), 1)
	for i := 0; i < 2; i++ {
		if !errors.Is(a.RemoveUser(owner), errProfileTCP) {
			t.Errorf("attempt %d: retirement not retried", i+1)
		}
		if session.ctx.Err() == nil || old.Running() || a.proc != nil {
			t.Errorf("attempt %d: stale session or process still active", i+1)
		}
	}
	f.Outbounds[1] = good
	if err := a.RemoveUser(owner); err != nil || a.proc == nil || !a.proc.Running() || a.proc == old {
		t.Fatal("removal did not recover")
	}
	for _, p := range a.profilePaths {
		if p.current != nil {
			t.Fatal("revoked path rearmed")
		}
	}
	current := a.proc
	if err := a.RemoveUser(owner); err != nil || a.proc != current {
		t.Fatal("completed removal not idempotent")
	}
}

func TestEntryInterruptDuringRender(t *testing.T) {
	a, core, f := newInterruptFixture(t, "")
	// Interrupt after taking the configuration snapshot but before spawning.
	stopped := false
	a.cfg.RunCmd = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if !stopped && len(args) > 0 && args[0] == "-test" {
			stopped = true
			if err := a.InterruptEntry(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return core.run(ctx, name, args...)
	}
	err := a.regenerateAndRestart(t.Context())
	if !stopped {
		t.Fatal("missed validation barrier")
	}
	if err == nil || a.proc != nil {
		t.Fatal("stale render relaunched the interrupted profile")
	}
	raw, _ := json.Marshal(f)
	if a.RestartClosedEntry(t.Context(), raw, nil) == nil || a.regenerateAndRestart(t.Context()) == nil || a.proc != nil {
		t.Fatal("stale profile reopened after interruption")
	}
	closed := *f
	closed.RoutingRules = closed.RoutingRules[1:]
	raw, _ = json.Marshal(closed)
	bin := a.cfg.BinaryPath
	a.cfg.BinaryPath = bin + ".missing"
	if a.RestartClosedEntry(t.Context(), raw, nil) == nil || a.proc != nil {
		t.Fatal("missing binary accepted")
	}
	a.cfg.BinaryPath = bin
	if err := a.RestartClosedEntry(t.Context(), raw, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := a.EntryDrawingProof(raw, nil, false); !ok {
		t.Fatal("ordinary entry not restored")
	}
	if a.RestartClosedEntry(t.Context(), raw, nil) == nil {
		t.Fatal("admitted unsolicited restart")
	}
}
