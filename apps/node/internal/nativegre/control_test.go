package nativegre

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

var errFixtureFailure = errors.New("synthetic backend failure")

type memoryJournal struct {
	mu        sync.Mutex
	records   map[Slot]Record
	failPhase Phase
}

func (j *memoryJournal) Lock(context.Context, Slot) (func(), error) {
	j.mu.Lock()
	return j.mu.Unlock, nil
}

func (j *memoryJournal) Load(_ context.Context, key Slot) (Record, error) {
	return j.records[key], nil
}

func (j *memoryJournal) Store(_ context.Context, key Slot, record Record) error {
	if record.Phase == j.failPhase {
		return errFixtureFailure
	}
	j.records[key] = record
	return nil
}

type fakeKernel struct {
	observed             Observation
	drawing              NetlinkPlan
	guard                FencePlan
	permit               time.Time
	openCount            int
	events               []string
	foreign              Owner
	failRoute, failClose bool
	probe                NativeGREACK
	now                  *time.Time
}

func (k *fakeKernel) Observe(context.Context, Owner, NativeGREPlan) (Observation, error) {
	observed := k.observed
	observed.ObservedAt = *k.now
	return observed, nil
}

func (k *fakeKernel) PrepareOwned(_ context.Context, drawing NetlinkPlan, token string) error {
	k.events = append(k.events, "routes")
	if token != k.observed.Token || k.guard.Owner != drawing.Owner || !k.permit.IsZero() {
		return ErrNativeGREConflict
	}
	k.drawing = drawing
	if k.failRoute {
		return errFixtureFailure // A partial write requires cleanup.
	}
	return nil
}

func (k *fakeKernel) CheckOwned(_ context.Context, drawing NetlinkPlan) error {
	if !reflect.DeepEqual(drawing, k.drawing) {
		return ErrNativeGREConflict
	}
	return nil
}

func (k *fakeKernel) RemoveOwned(_ context.Context, owner Owner) error {
	k.events = append(k.events, "remove")
	if owner == k.foreign || k.allows() {
		return ErrNativeGREConflict
	}
	if k.drawing.Owner == owner {
		k.drawing = NetlinkPlan{}
	}
	return nil
}

func (k *fakeKernel) FenceClosed(_ context.Context, fence FencePlan) error {
	k.events = append(k.events, "deny")
	if k.allows() || fence.Owner == k.foreign {
		return ErrNativeGREConflict
	}
	k.guard = fence
	return nil
}

func (k *fakeKernel) CheckProbeFence(ctx context.Context, d Drawing) (ProbeWitness, error) {
	if k.allows() || !reflect.DeepEqual(k.guard, d.Fence) || !reflect.DeepEqual(k.drawing, d.Netlink) {
		return ProbeWitness{}, ErrNativeGREConflict
	}
	return ProbeWitness{TableHandle: 1, InterfaceIndex: 92}, ctx.Err()
}
func (k *fakeKernel) OpenProbed(ctx context.Context, p FencePlan, w ProbeWitness) error {
	if !w.valid() {
		return ErrNativeGREConflict
	}
	return k.OpenOwned(ctx, p)
}

func (k *fakeKernel) OpenOwned(_ context.Context, fence FencePlan) error {
	k.events = append(k.events, "open")
	if !reflect.DeepEqual(k.guard, fence) || !k.now.Before(fence.ValidUntil) {
		return ErrNativeGREUnready
	}
	k.openCount++
	k.permit = fence.ValidUntil
	return nil
}

func (k *fakeKernel) CheckOpen(_ context.Context, fence FencePlan) error {
	if !k.allows() || !reflect.DeepEqual(k.guard, fence) || !k.permit.Equal(fence.ValidUntil) {
		return ErrNativeGREUnready
	}
	return nil
}

func (k *fakeKernel) CloseOwned(_ context.Context, owner Owner) error {
	k.events = append(k.events, "close")
	if k.failClose {
		return errFixtureFailure
	}
	if k.guard.Owner == owner {
		k.permit = time.Time{}
	}
	return nil
}

func (k *fakeKernel) ProbeClosed(_ context.Context, drawing Drawing) (NativeGREACK, error) {
	if k.allows() || !reflect.DeepEqual(drawing.Fence, k.guard) {
		return NativeGREACK{}, ErrNativeGREUnready
	}
	return k.probe, nil
}

func (k *fakeKernel) allows() bool {
	return !k.permit.IsZero() && k.now.Before(k.permit)
}

type testControl struct {
	control *Control
	kernel  *fakeKernel
	journal *memoryJournal
	timers  []func()
	fence   NativeGREFence
	fixture *fixture
}

func newTestControl(t *testing.T, f *fixture, side Side) *testControl {
	t.Helper()
	local, peer := &f.entry, &f.exit
	if side == ExitSide {
		local, peer = peer, local
	}
	j := &memoryJournal{records: map[Slot]Record{}}
	k := &fakeKernel{observed: *local, now: &f.now, foreign: Owner{Slot: Slot{LinkID: testID(50)}}}
	e, err := NewExecutor(Endpoint{Namespace: local.Namespace, NodeID: local.Claims.NodeID, Generation: local.Generation}, k, k, j)
	if err != nil {
		t.Fatal(err)
	}
	h := &testControl{journal: j, kernel: k, fixture: f}
	e.now = func() time.Time { return f.now }
	e.after = func(_ time.Duration, fn func()) { h.timers = append(h.timers, fn) }
	h.control, err = NewControl(e, func(context.Context, NativeGREFence) (Admission, error) {
		return Admission{Plan: f.plan, Pair: f.pair, Peer: peer.Claims,
			Entry: NativeGREAgent{NodeID: f.entry.Claims.NodeID, Generation: f.entry.Generation, NativeGREv1: true},
			Exit:  NativeGREAgent{NodeID: f.exit.Claims.NodeID, Generation: f.exit.Generation, NativeGREv1: true}}, nil
	}, k)
	if err != nil {
		t.Fatal(err)
	}
	h.setPlan(t, side)
	return h
}

func (h *testControl) setPlan(t *testing.T, side Side) {
	t.Helper()
	plan := h.fixture.plan
	digest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	h.fence = planFence(plan, side, digest)
	ack := NativeGREACK{NodeID: h.fence.NodeID, Generation: h.fence.Generation, PlanSHA256: digest,
		Revision: plan.Revision, ObservedAt: h.fixture.now, OuterMTU: 1500,
		KernelGRE: true, PeerRoute: true, Protocol47: true, ReturnPath: true, PMTUAndMSS: true}
	for _, policy := range plan.Policies {
		ack.Egress = append(ack.Egress, NativeGREEgressACK{Source: policy.Source, SNAT: policy.SNAT, TCP: true, UDP: true, ICMP: true})
	}
	h.kernel.probe = ack
}

func (h *testControl) prepare(ctx context.Context) (NativeGREFence, error) {
	return h.control.Prepare(ctx, NativeGREPrepareRequest{Fence: h.fence, Plan: h.fixture.plan})
}

func prepareAndProbe(t *testing.T, ctx context.Context, h *testControl) NativeGREACK {
	t.Helper()
	if ack, err := h.prepare(ctx); err != nil || !sameFence(h.fence, ack) || h.kernel.allows() {
		t.Fatalf("prepare failed or opened traffic: %v", err)
	}
	ack, err := h.control.Probe(ctx, h.fence)
	if err != nil || h.kernel.allows() {
		t.Fatalf("probe failed or opened traffic: %v", err)
	}
	return ack
}

func TestControlPairedCommitAndLocalExpiry(t *testing.T) {
	ctx := t.Context()
	f := testFixture()
	entry, exit := newTestControl(t, &f, EntrySide), newTestControl(t, &f, ExitSide)
	exitACK := prepareAndProbe(t, ctx, exit)
	entryACK := prepareAndProbe(t, ctx, entry)
	if _, err := exit.prepare(ctx); err != nil || !slices.Equal(exit.kernel.events, []string{"deny", "routes"}) {
		t.Fatalf("repeat prepare mutated state: %v, %v", err, exit.kernel.events)
	}
	request := NativeGRECommitRequest{Fence: entry.fence, EntryProbe: entryACK, ExitProbe: exitACK}
	if _, err := entry.control.Commit(ctx, request); !errors.Is(err, ErrNativeGREUnready) || entry.kernel.allows() {
		t.Fatalf("entry committed without exit receipt: %v", err)
	}
	badProbe := exitACK
	badProbe.Egress = slices.Clone(exitACK.Egress)
	badProbe.Egress[0].ICMP = false
	exitRequest := NativeGRECommitRequest{Fence: exit.fence, EntryProbe: entryACK, ExitProbe: badProbe}
	if _, err := exit.control.Commit(ctx, exitRequest); !errors.Is(err, ErrNativeGREUnready) || exit.kernel.allows() {
		t.Fatalf("forged local probe accepted: %v", err)
	}
	exitRequest.ExitProbe = exitACK
	exitRequest.EntryProbe.Generation = testID(55)
	if _, err := exit.control.Commit(ctx, exitRequest); !errors.Is(err, ErrNativeGREUnready) || exit.kernel.allows() {
		t.Fatalf("wrong peer generation accepted: %v", err)
	}
	exitRequest.EntryProbe = entryACK
	exitReceipt, err := exit.control.Commit(ctx, exitRequest)
	if err != nil || !exit.kernel.allows() {
		t.Fatalf("exit commit: %v", err)
	}
	request.ExitCommitted = &exitReceipt
	if _, err := entry.control.Commit(ctx, request); err != nil || !entry.kernel.allows() {
		t.Fatalf("entry commit: %v", err)
	}
	f.now = f.now.Add(time.Second)
	if _, err := entry.control.Commit(ctx, request); err != nil || entry.kernel.openCount != 1 ||
		!entry.kernel.permit.Equal(f.plan.ValidUntil) {
		t.Fatalf("commit replay reopened or extended permit: %v", err)
	}
	f.now = f.plan.ValidUntil
	if entry.kernel.allows() || exit.kernel.allows() {
		t.Fatal("permit survives its simulated kernel deadline")
	}
	if _, err := entry.control.Commit(ctx, request); !errors.Is(err, ErrNativeGREUnready) {
		t.Fatalf("commit at expiry: %v", err)
	}
	for _, h := range []*testControl{entry, exit} {
		h.timers[0]()
		if h.kernel.drawing.Tunnel.Name != "" || h.kernel.guard.Tunnel.Name == "" ||
			!slices.Equal(h.kernel.events, []string{"deny", "routes", "open", "close", "remove"}) {
			t.Fatalf("incorrect cleanup order: %v", h.kernel.events)
		}
	}
}

func TestControlRevokeFencesDelayAndRestart(t *testing.T) {
	ctx := t.Context()
	f := testFixture()
	exit := newTestControl(t, &f, ExitSide)
	revoked := exit.fence
	owner, err := exit.control.parse(revoked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exit.control.Revoke(ctx, revoked); err != nil {
		t.Fatal(err)
	}
	// New agent instance with the same durable journal.
	restarted := newTestControl(t, &f, ExitSide)
	restarted.control.executor.journal = exit.journal
	if _, err := restarted.prepare(ctx); !errors.Is(err, ErrNativeGREConflict) || len(restarted.kernel.events) != 0 {
		t.Fatalf("delayed prepare bypassed revoke: %v", err)
	}
	if _, err := restarted.control.Commit(ctx, NativeGRECommitRequest{Fence: revoked}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("late commit bypassed revoke: %v", err)
	}
	f.plan.Revision = "2"
	f.plan.AttemptID = testID(8)
	f.now = f.now.Add(time.Second)
	f.plan.IssuedAt = f.now
	f.plan.ValidUntil = f.now.Add(30 * time.Second)
	restarted.setPlan(t, ExitSide)
	prepareAndProbe(t, ctx, restarted)
	f.now = revoked.ValidUntil
	if err := restarted.control.executor.Expire(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.control.Revoke(ctx, revoked); err != nil ||
		!slices.Equal(restarted.kernel.events, []string{"deny", "routes"}) {
		t.Fatalf("old expiry/revoke affected newer revision: %v", err)
	}
	if err := restarted.control.executor.Recover(ctx, owner.Slot); err != nil ||
		!slices.Equal(restarted.kernel.events, []string{"deny", "routes", "close", "remove"}) {
		t.Fatalf("recovery did not close the durable owner: %v", err)
	}
}

func TestControlRollbackConfinesEffects(t *testing.T) {
	ctx := t.Context()
	t.Run("partial-netlink", func(t *testing.T) {
		f := testFixture()
		h := newTestControl(t, &f, ExitSide)
		h.kernel.failRoute, h.kernel.failClose = true, true
		if _, err := h.prepare(ctx); !errors.Is(err, errFixtureFailure) ||
			!slices.Equal(h.kernel.events, []string{"deny", "routes", "close"}) {
			t.Fatalf("removed route before close confirmed: %v, %v", err, h.kernel.events)
		}
		h.kernel.failClose = false
		if _, err := h.control.Revoke(ctx, h.fence); err != nil ||
			!slices.Equal(h.kernel.events, []string{"deny", "routes", "close", "close", "remove"}) {
			t.Fatalf("could not finish scoped cleanup: %v, %v", err, h.kernel.events)
		}
	})
	t.Run("partial-commit", func(t *testing.T) {
		f := testFixture()
		entry, exit := newTestControl(t, &f, EntrySide), newTestControl(t, &f, ExitSide)
		exitACK := prepareAndProbe(t, ctx, exit)
		entryACK := prepareAndProbe(t, ctx, entry)
		exit.journal.failPhase = Active
		if _, err := exit.control.Commit(ctx, NativeGRECommitRequest{Fence: exit.fence, EntryProbe: entryACK, ExitProbe: exitACK}); !errors.Is(err, errFixtureFailure) ||
			exit.kernel.allows() || !slices.Equal(exit.kernel.events, []string{"deny", "routes", "open", "close", "remove"}) {
			t.Fatalf("commit failure left effects: %v, %v", err, exit.kernel.events)
		}
	})
}

func TestControlRevokeActiveAndRejectMissingPermit(t *testing.T) {
	for _, missing := range []bool{false, true} {
		name := "revoke"
		if missing {
			name = "missing-permit"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := testFixture()
			entry, exit := newTestControl(t, &f, EntrySide), newTestControl(t, &f, ExitSide)
			exitACK := prepareAndProbe(t, ctx, exit)
			entryACK := prepareAndProbe(t, ctx, entry)
			request := NativeGRECommitRequest{Fence: exit.fence, EntryProbe: entryACK, ExitProbe: exitACK}
			if _, err := exit.control.Commit(ctx, request); err != nil {
				t.Fatal(err)
			}
			if missing {
				exit.kernel.permit = time.Time{}
				if _, err := exit.control.Commit(ctx, request); !errors.Is(err, ErrNativeGREUnready) {
					t.Fatalf("commit replay confirmed a missing permit: %v", err)
				}
			} else if _, err := exit.control.Revoke(ctx, exit.fence); err != nil {
				t.Fatal(err)
			}
			if _, err := exit.control.Commit(ctx, request); !errors.Is(err, ErrNativeGREConflict) ||
				exit.kernel.openCount != 1 || exit.kernel.allows() || exit.kernel.drawing.Tunnel.Name != "" {
				t.Fatalf("late commit changed closed state: %v", err)
			}
		})
	}
}
