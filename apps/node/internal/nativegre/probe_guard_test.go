//go:build linux

package nativegre

import (
	"context"
	"errors"
	"testing"
)

type probeFenceGuard struct {
	*fakeKernel
	witnesses  []ProbeWitness
	beforeErr  error
	afterErr   error
	checks     int
	beforeHook func()
}

func (g *probeFenceGuard) CheckProbeFence(_ context.Context, _ Drawing) (ProbeWitness, error) {
	g.checks++
	if g.checks == 1 {
		if g.beforeHook != nil {
			g.beforeHook()
		}
		if g.beforeErr != nil {
			return ProbeWitness{}, g.beforeErr
		}
	} else if g.afterErr != nil {
		return ProbeWitness{}, g.afterErr
	}
	if len(g.witnesses) == 0 {
		return ProbeWitness{}, ErrNativeGREConflict
	}
	index := g.checks - 1
	if index >= len(g.witnesses) {
		index = len(g.witnesses) - 1
	}
	return g.witnesses[index], nil
}

type mutatingProbeBackend struct {
	base   ProbeBackend
	calls  int
	mutate bool
}

func (p *mutatingProbeBackend) ProbeClosed(ctx context.Context, drawing Drawing) (NativeGREACK, error) {
	p.calls++
	ack, err := p.base.ProbeClosed(ctx, drawing)
	if err == nil && p.mutate && len(drawing.Netlink.Rules) > 0 {
		drawing.Netlink.Rules[0].Priority++
	}
	return ack, err
}

func newProbeGuardControl(t *testing.T, f *fixture, side Side) (*testControl, *probeFenceGuard, *mutatingProbeBackend) {
	t.Helper()
	h := newTestControl(t, f, side)
	guard := &probeFenceGuard{
		fakeKernel: h.kernel,
		witnesses:  []ProbeWitness{{TableHandle: 11, InterfaceIndex: 7}, {TableHandle: 11, InterfaceIndex: 7}},
	}
	h.control.executor.fence = guard
	probe := &mutatingProbeBackend{base: h.kernel, mutate: true}
	h.control.probes = probe
	return h, guard, probe
}

func probeGuardRecord(t *testing.T, h *testControl) Record {
	t.Helper()
	owner, err := h.control.parse(h.fence)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := h.journal.Lock(t.Context(), owner.Slot)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	record, err := h.journal.Load(t.Context(), owner.Slot)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestControlProbeGuardRejectsBeforeProbeClosed(t *testing.T) {
	f := testFixture()
	h, guard, probe := newProbeGuardControl(t, &f, ExitSide)
	if _, err := h.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	guard.beforeErr = errFixtureFailure
	if _, err := h.control.Probe(t.Context(), h.fence); !errors.Is(err, errFixtureFailure) {
		t.Fatalf("pre-probe guard error was not returned: %v", err)
	}
	if guard.checks != 1 || probe.calls != 0 {
		t.Fatal("ProbeClosed ran before the initial fence check")
	}
	if got := probeGuardRecord(t, h); got.ProbeSHA != [32]byte{} {
		t.Fatal("failed probe wrote ProbeSHA")
	}
}

func TestControlProbeGuardRejectsChangedWitnessAfterProbe(t *testing.T) {
	f := testFixture()
	h, guard, probe := newProbeGuardControl(t, &f, ExitSide)
	if _, err := h.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	guard.witnesses[1] = ProbeWitness{TableHandle: 12, InterfaceIndex: 7}
	if _, err := h.control.Probe(t.Context(), h.fence); err == nil {
		t.Fatal("changed table handle was accepted")
	}
	if guard.checks != 2 || probe.calls != 1 {
		t.Fatal("post-probe fence check did not run exactly once")
	}
	if got := probeGuardRecord(t, h); got.ProbeSHA != [32]byte{} {
		t.Fatal("post-probe guard failure wrote ProbeSHA")
	}
}

func TestControlProbeGuardSuccessRechecksOriginalDrawing(t *testing.T) {
	f := testFixture()
	h, guard, probe := newProbeGuardControl(t, &f, ExitSide)
	if _, err := h.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.control.Probe(t.Context(), h.fence); err != nil {
		t.Fatal(err)
	}
	if guard.checks != 2 || probe.calls != 1 {
		t.Fatal("successful probe did not perform both checks")
	}
	if got := probeGuardRecord(t, h); got.ProbeSHA == [32]byte{} {
		t.Fatal("successful probe did not persist ProbeSHA")
	}
}

func TestControlProbeClearsPreviousSHAOnSecondFailure(t *testing.T) {
	f := testFixture()
	h, guard, probe := newProbeGuardControl(t, &f, ExitSide)
	if _, err := h.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.control.Probe(t.Context(), h.fence); err != nil {
		t.Fatal(err)
	}
	if probeGuardRecord(t, h).ProbeSHA == [32]byte{} {
		t.Fatal("first probe did not persist ProbeSHA")
	}
	owner, err := h.control.parse(h.fence)
	if err != nil {
		t.Fatal(err)
	}
	observedCleared := false
	guard.beforeHook = func() {
		observedCleared = h.journal.records[owner.Slot].ProbeSHA == [32]byte{}
	}
	guard.checks = 0
	guard.beforeErr = errFixtureFailure
	guard.afterErr = nil
	if _, err := h.control.Probe(t.Context(), h.fence); !errors.Is(err, errFixtureFailure) {
		t.Fatalf("second probe error was not returned: %v", err)
	}
	if !observedCleared || probeGuardRecord(t, h).ProbeSHA != [32]byte{} {
		t.Fatal("second failed probe did not clear ProbeSHA before backend")
	}
	if probe.calls != 1 {
		t.Fatal("failed second probe reached ProbeClosed")
	}
}
