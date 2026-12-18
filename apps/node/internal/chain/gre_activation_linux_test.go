package chain

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type greBoundFake struct {
	*fakeGRE
	log             []string
	pings           int
	failPing        bool
	failLookup      bool
	loseLookupReply bool
	mainRoute       bool
}

func (f *greBoundFake) runBound(ctx context.Context, name string, args ...string) ([]byte, error) {
	full := strings.Join(args, " ")
	if name == "fake-ping" {
		f.log = append(f.log, "ping")
		f.pings++
		want := []string{"-4", "-n", "-I", "gre-l3", "-I", "172.23.197.1", "-M", "do", "-s", "1372", "-c", "1", "-W", "2", "172.23.197.2"}
		if !slices.Equal(args, want) || len(f.rules) != 2 || f.failPing {
			return nil, errors.New("synthetic unreachable or unbound echo")
		}
		return nil, nil
	}
	if full == "-j -N -4 route get 172.23.197.2 from 172.23.197.1 oif gre-l3" {
		f.log = append(f.log, "bound lookup")
		if f.mainRoute {
			return []byte(`[{"dev":"eth0","table":254}]`), nil
		}
		return []byte(`[{"dev":"gre-l3","table":100003}]`), nil
	}
	if full == "-j -N -4 route get 172.23.197.2 from 172.23.197.1" {
		f.log = append(f.log, "return lookup")
		return []byte(`[{"dev":"gre-l3","table":100003}]`), nil
	}
	if strings.HasPrefix(full, "-4 rule ") {
		op := args[2]
		isGuard := args[3] == "pref"
		label := "lookup"
		if isGuard {
			label = "guard"
		}
		f.log = append(f.log, op+" "+label)
		if op == "add" && !isGuard && f.failLookup {
			return nil, errors.New("synthetic lookup add failure")
		}
		out, err := f.fakeGRE.run(ctx, name, args...)
		if err == nil && op == "add" && !isGuard && f.loseLookupReply {
			return nil, errors.New("synthetic lost lookup reply")
		}
		return out, err
	}
	if strings.HasPrefix(full, "link delete") {
		f.log = append(f.log, "delete link")
	}
	return f.fakeGRE.run(ctx, name, args...)
}

func greBoundFixture(t *testing.T) (GREConfig, *greBoundFake, GRESpec) {
	t.Helper()
	cfg, fake, spec := greFixture(t)
	bound := &greBoundFake{fakeGRE: fake}
	cfg.Run, cfg.PingBin = bound.runBound, "fake-ping"
	return cfg, bound, spec
}

func TestGREBoundProbeGuardsLookupAndCleansUp(t *testing.T) {
	cfg, fake, spec := greBoundFixture(t)
	m := newTestGRE(t, cfg)
	ctx := t.Context()
	fake.failLookup = true
	if _, err := m.Prepare(ctx, 17, spec); err == nil ||
		!slices.Equal(fake.log, []string{"add guard", "add lookup"}) || len(fake.rules) != 1 || fake.link != nil || fake.pings != 0 {
		t.Fatalf("failed lookup left reachable path: log=%v rules=%v err=%v", fake.log, fake.rules, err)
	}
	fake.failLookup, fake.mainRoute = false, true
	m = newTestGRE(t, cfg)
	if _, err := m.Prepare(ctx, 17, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ProbeBound(ctx, spec.LinkID, 17); !errors.Is(err, ErrGREUnverified) || fake.pings != 0 {
		t.Fatalf("physical route ran ping: %v", err)
	}
	fake.mainRoute = false
	if path, err := m.ProbeBound(ctx, spec.LinkID, 17); err != nil || path.Interface != "gre-l3" || fake.pings != 1 {
		t.Fatalf("bound retry: path=%+v err=%v", path, err)
	}
	if err := m.Withdraw(ctx, spec.LinkID, 18); err != nil {
		t.Fatal(err)
	}
	want := []string{"add guard", "add lookup", "add lookup", "return lookup", "bound lookup", "return lookup", "bound lookup", "ping",
		"del lookup", "delete link", "del guard"}
	if !slices.Equal(fake.log, want) || len(fake.rules) != 0 || fake.link != nil || fake.route != nil {
		t.Fatalf("cleanup order or resources: %v", fake.log)
	}
}

func TestGREBoundProbeRecoversLostRuleReplyAndRejectsOccupiedPriority(t *testing.T) {
	cfg, fake, spec := greBoundFixture(t)
	ctx := t.Context()
	m := newTestGRE(t, cfg)
	fake.loseLookupReply = true
	if _, err := m.Prepare(ctx, 8, spec); err == nil || fake.link != nil || fake.pings != 0 {
		t.Fatalf("prepare after ambiguous lookup: %v", err)
	}
	fake.loseLookupReply = false
	m = newTestGRE(t, cfg)
	if _, err := m.Prepare(ctx, 8, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ProbeBound(ctx, spec.LinkID, 8); err != nil || len(fake.rules) != 2 || fake.pings != 1 {
		t.Fatalf("retry after lost reply added duplicate or failed: rules=%v err=%v", fake.rules, err)
	}
	fake.rules = append(fake.rules, grePolicyRule{Priority: 16007, Src: "192.0.2.1"})
	before := len(fake.log)
	if err := m.Withdraw(ctx, spec.LinkID, 9); !errors.Is(err, ErrGREConflict) ||
		len(fake.log) != before || fake.link == nil {
		t.Fatalf("foreign policy was touched: log=%v err=%v", fake.log, err)
	}
}

type fakeGRESelector struct {
	calls      int
	blocks     int
	active     bool
	failSelect bool
	deadline   time.Time
}

func (s *fakeGRESelector) SelectGRE(_ context.Context, path GREPath, deadline time.Time) error {
	if path.Interface != "gre-l3" || path.Table != 100003 {
		return errors.New("unbound selector path")
	}
	s.calls++
	s.active, s.deadline = true, deadline
	if s.failSelect {
		return errors.New("synthetic partial selection")
	}
	return nil
}

func (s *fakeGRESelector) BlockGRE(context.Context) error {
	s.blocks++
	s.active = false
	return nil
}

func greActivationFixture(t *testing.T) (*GRECoordinator, GREAttempt, *greBoundFake, *fakeGRESelector, *time.Time) {
	t.Helper()
	cfg, fake, spec := greBoundFixture(t)
	selector := &fakeGRESelector{}
	control, err := NewGRECoordinator(newTestGRE(t, cfg), selector)
	if err != nil {
		t.Fatal(err)
	}
	attempt := GREAttempt{
		ID: uuid.New(), LocalNode: uuid.New(), PeerNode: uuid.New(), PeerGeneration: uuid.New(), Revision: 17, Spec: spec,
	}
	now := time.Now()
	control.now = func() time.Time { return now }
	return control, attempt, fake, selector, &now
}

func greMirror(a GREAttempt, phase GREPhase, until time.Time) GREProof {
	s := a.Spec
	s.OuterLocal, s.OuterPeer = s.OuterPeer, s.OuterLocal
	s.InnerLocal, s.InnerPeer = s.InnerPeer, s.InnerLocal
	return GREProof{Attempt: a.ID, LocalNode: a.PeerNode, PeerNode: a.LocalNode,
		Generation: a.PeerGeneration, Phase: phase, Revision: a.Revision, Spec: s, ExpiresAt: until}
}

func TestGREProbeRequiresBothPreparedEnds(t *testing.T) {
	c, a, fake, gate, now := greActivationFixture(t)
	ctx := t.Context()
	if _, err := c.Prepared(a.ID, a.Revision); !errors.Is(err, ErrGREStale) {
		t.Fatalf("prepared before prepare: %v", err)
	}
	if err := c.Prepare(ctx, a); err != nil {
		t.Fatal(err)
	}
	if local, err := c.Prepared(a.ID, a.Revision); err != nil || local.Phase != GREPrepared || local.Generation != c.Generation() {
		t.Fatalf("local prepare proof: %+v %v", local, err)
	}
	wrongPhase := func(context.Context, GREAttempt, GREPhase) (GREProof, error) {
		return greMirror(a, GREProbed, now.Add(10*time.Second)), nil
	}
	for _, confirm := range []GREPeerConfirm{nil, wrongPhase} {
		if _, err := c.Probe(ctx, a.ID, a.Revision, confirm); !errors.Is(err, ErrGREUnverified) || fake.pings != 0 || gate.active {
			t.Fatalf("probed without two prepared ends: %v", err)
		}
	}
}

func TestGREActivationRequiresFreshMirroredPeerProof(t *testing.T) {
	ctx := t.Context()
	for _, label := range []string{"missing", "phase", "revision", "generation", "attempt", "peer identity", "outer", "inner", "MTU", "expiry", "timeout"} {
		t.Run(label, func(t *testing.T) {
			c, a, _, gate, now := greActivationFixture(t)
			if err := c.Prepare(ctx, a); err != nil {
				t.Fatal(err)
			}
			preparePeer := func(_ context.Context, _ GREAttempt, phase GREPhase) (GREProof, error) {
				return greMirror(a, phase, now.Add(20*time.Second)), nil
			}
			local, err := c.Probe(ctx, a.ID, a.Revision, preparePeer)
			if err != nil {
				t.Fatal(err)
			}
			mirror := greMirror(a, GREProbed, now.Add(20*time.Second))
			switch label {
			case "phase":
				mirror.Phase = GREPrepared
			case "revision":
				mirror.Revision--
			case "generation":
				mirror.Generation = uuid.New()
			case "attempt":
				mirror.Attempt = uuid.New()
			case "peer identity":
				mirror.LocalNode = uuid.New()
			case "outer":
				mirror.Spec.OuterPeer = mirror.Spec.OuterLocal
			case "inner":
				mirror.Spec.InnerLocal = mirror.Spec.InnerPeer
			case "MTU":
				mirror.Spec.MTU--
			case "expiry":
				mirror.ExpiresAt = *now
			}
			confirm := GREPeerConfirm(func(context.Context, GREAttempt, GREPhase) (GREProof, error) {
				if label == "timeout" {
					return GREProof{}, context.DeadlineExceeded
				}
				return mirror, nil
			})
			if label == "missing" {
				confirm = nil
			}
			if err := c.Activate(ctx, local, confirm); !errors.Is(err, ErrGREUnverified) || gate.calls != 0 || gate.active {
				t.Fatalf("unverified selector activated: calls=%d active=%v err=%v", gate.calls, gate.active, err)
			}
		})
	}
}

func TestGREActivationBlocksOnLossAndRestoresAfterBothProbes(t *testing.T) {
	ctx := t.Context()
	c, a, fake, gate, now := greActivationFixture(t)
	if err := c.Prepare(ctx, a); err != nil {
		t.Fatal(err)
	}
	peerExpiry := now.Add(20 * time.Second)
	confirm := func(_ context.Context, want GREAttempt, phase GREPhase) (GREProof, error) {
		if want != a {
			t.Fatalf("wrong peer lookup: %+v", want)
		}
		return greMirror(a, phase, peerExpiry), nil
	}
	local, err := c.Probe(ctx, a.ID, a.Revision, confirm)
	if err != nil || gate.active {
		t.Fatalf("local proof selected a route: %v", err)
	}
	*now = now.Add(time.Second)
	if replay, err := c.Probe(ctx, a.ID, a.Revision, confirm); err != nil || replay != local {
		t.Fatalf("duplicate probe changed the proof: %v", err)
	}
	if replay, err := c.Probed(a.ID, a.Revision); err != nil || replay != local {
		t.Fatalf("observed proof changed: %v", err)
	}
	for range 2 {
		if err := c.Activate(ctx, local, confirm); err != nil || !gate.active || gate.calls != 1 || !gate.deadline.Equal(peerExpiry) {
			t.Fatalf("stable replay: active=%v selections=%d err=%v", gate.active, gate.calls, err)
		}
	}
	if ack, err := c.Activated(a.ID, a.Revision); err != nil || ack.Phase != GREActivated || !ack.ExpiresAt.Equal(peerExpiry) {
		t.Fatalf("wrong local activation ACK: %+v %v", ack, err)
	}
	fake.failPing = true
	if _, err := c.Probe(ctx, a.ID, a.Revision, confirm); !errors.Is(err, ErrGREUnverified) || gate.active {
		t.Fatalf("outage kept selection: active=%v err=%v", gate.active, err)
	}
	if _, err := c.Activated(a.ID, a.Revision); !errors.Is(err, ErrGREUnverified) {
		t.Fatalf("outage provided activation ACK: %v", err)
	}
	fake.failPing = false
	if err := c.Activate(ctx, local, confirm); err == nil || gate.active {
		t.Fatalf("pre-outage proof activated: %v", err)
	}
	*now = now.Add(time.Second)
	local, err = c.Probe(ctx, a.ID, a.Revision, confirm)
	if err != nil {
		t.Fatal(err)
	}
	gate.failSelect = true
	if err := c.Activate(ctx, local, confirm); err == nil || gate.active {
		t.Fatalf("partial selection escaped rollback: %v", err)
	}
	gate.failSelect = false
	local, err = c.Probe(ctx, a.ID, a.Revision, confirm)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Activate(ctx, local, confirm); err != nil || !gate.active || gate.calls != 3 {
		t.Fatalf("recovery: active=%v selections=%d err=%v", gate.active, gate.calls, err)
	}

	stale := a
	stale.ID = uuid.New()
	if err := c.Prepare(ctx, stale); !errors.Is(err, ErrGREConflict) || !gate.active {
		t.Fatalf("older phase replaced active selection: %v", err)
	}
	restartedGate := &fakeGRESelector{}
	restarted, err := NewGRECoordinator(newTestGRE(t, c.manager.cfg), restartedGate)
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Prepare(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Activate(ctx, local, confirm); !errors.Is(err, ErrGREStale) || restartedGate.calls != 0 {
		t.Fatalf("old generation proof after restart: %v", err)
	}
	*now = peerExpiry
	if _, err := c.Activated(a.ID, a.Revision); !errors.Is(err, ErrGREUnverified) {
		t.Fatalf("expired selection provided activation ACK: %v", err)
	}
	for range 2 {
		if err := c.Withdraw(ctx, a.Spec.LinkID, a.Revision+1); err != nil || gate.active || len(fake.rules) != 0 {
			t.Fatalf("withdraw active leg: %v", err)
		}
	}
}

func TestGREActivationRejectsConfirmationRacingWithSuspension(t *testing.T) {
	ctx := t.Context()
	c, a, _, gate, now := greActivationFixture(t)
	if err := c.Prepare(ctx, a); err != nil {
		t.Fatal(err)
	}
	local, err := c.Probe(ctx, a.ID, a.Revision, func(_ context.Context, _ GREAttempt, phase GREPhase) (GREProof, error) {
		if _, err := c.Prepared(a.ID, a.Revision); err != nil {
			return GREProof{}, err
		}
		return greMirror(a, phase, now.Add(20*time.Second)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	confirm := func(_ context.Context, _ GREAttempt, phase GREPhase) (GREProof, error) {
		if err := c.Suspend(ctx, a.ID, a.Revision); err != nil {
			return GREProof{}, err
		}
		return greMirror(a, phase, now.Add(20*time.Second)), nil
	}
	if err := c.Activate(ctx, local, confirm); !errors.Is(err, ErrGREStale) || gate.calls != 0 || gate.active {
		t.Fatalf("late confirmation selected a suspended path: %v", err)
	}
}
