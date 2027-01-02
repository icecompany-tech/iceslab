package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type idleAgentFunc func(context.Context, IdleProbeRequest) (IdleProbeReport, error)

func (f idleAgentFunc) ProbeIdle(ctx context.Context, q IdleProbeRequest) (IdleProbeReport, error) {
	return f(ctx, q)
}

type idleFixture struct {
	*fixture
	since, last time.Time
	status      Status
	calls       []IdleProbeRequest
	change      func(IdleProbeRequest, *IdleProbeReport) error
}

func newIdleFixture(t *testing.T) *idleFixture {
	f := newFixture(t)
	return &idleFixture{fixture: f, since: f.now, status: Active}
}

// advance supplies independently issued permits. It does not assume that
// refreshing a revision proves uninterrupted forwarding.
func (f *idleFixture) advance(d time.Duration) {
	f.now = f.now.Add(d)
	f.plan.IssuedAt = f.now
	f.plan.ValidUntil = f.now.Add(wire.NativeGRELifetime)
	f.plan.AttemptID[14]++
}

func (f *idleFixture) read(_ context.Context, link uuid.UUID) (IdlePath, error) {
	if link != f.plan.LinkID {
		return IdlePath{}, errors.New("foreign link")
	}
	p := f.plan
	digest, err := p.Digest()
	if err != nil {
		return IdlePath{}, err
	}
	ack := func(end wire.NativeGREEnd) wire.NativeGREACK {
		return wire.NativeGREACK{
			NodeID: end.NodeID, Generation: end.Generation, Revision: p.Revision, PlanSHA256: digest,
			ObservedAt: p.IssuedAt, OuterMTU: 1500, KernelGRE: true, PeerRoute: true,
			Protocol47: true, ReturnPath: true, PMTUAndMSS: true,
			Egress: []wire.NativeGREEgressACK{{Source: p.Policies[0].Source, SNAT: p.Policies[0].SNAT, TCP: true, UDP: true, ICMP: true}},
		}
	}
	return IdlePath{
		Record:    Record{Plan: p, PlanSHA256: digest, Status: f.status, EntryProbe: ack(p.Entry), ExitProbe: ack(p.Exit)},
		Admission: f.admission, ContinuousSince: f.since, LastClientTraffic: f.last,
	}, nil
}

func (f *idleFixture) prober(t *testing.T, policy IdleProbePolicy) *IdleProber {
	t.Helper()
	p, err := NewIdleProber(f.plan.LinkID, f.plan.PairID, policy, f.read,
		idleAgentFunc(func(ctx context.Context, q IdleProbeRequest) (IdleProbeReport, error) {
			t.Helper()
			f.calls = append(f.calls, q)
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > policy.Timeout ||
				q.Deadline.After(f.plan.ValidUntil) || q.Local.ValidUntil != f.plan.ValidUntil || q.Peer.ValidUntil != f.plan.ValidUntil {
				t.Fatal("probe changed or exceeded the current permit")
			}
			r := IdleProbeReport{
				ID: q.ID, Kind: q.Kind, Direction: q.Direction, Local: q.Local, Peer: q.Peer,
				Bytes: 80, Sent: 2, Received: 2, Latency: 25 * time.Millisecond, Protocol47: true,
			}
			if q.Kind != IdleKeepalive {
				r.HTTPS, r.UDPEcho, r.ObservedSNAT = true, true, f.plan.Policies[0].SNAT
			}
			if f.change != nil {
				err := f.change(q, &r)
				return r, err
			}
			return r, nil
		}), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNativeGREIdleDefaultCadenceAndPermit(t *testing.T) {
	f := newIdleFixture(t)
	p := f.prober(t, DefaultIdleProbePolicy())
	ctx := t.Context()
	start := f.now
	f.now = start.Add(59 * time.Second)
	if err := p.RunDue(ctx); err != nil || len(f.calls) != 0 {
		t.Fatalf("ran before the 60 second slot: %v", err)
	}
	f.now = start.Add(time.Minute)
	expiry := f.plan.ValidUntil
	if err := p.RunDue(ctx); !errors.Is(err, ErrIdleProbePermit) || len(f.calls) != 0 || f.plan.ValidUntil != expiry {
		t.Fatalf("probe bypassed or extended the original 30 second permit: %v", err)
	}

	// Time jumped over several slots. Exactly one check is due now.
	f.advance(4 * time.Minute)
	if err := p.RunDue(ctx); err != nil || len(f.calls) != 1 {
		t.Fatalf("single recovered tick: %v (%d calls)", err, len(f.calls))
	}
	q := f.calls[0]
	if q.Direction != IdleExitToEntry || q.Local.NodeID != f.plan.Exit.NodeID || q.Peer.NodeID != f.plan.Entry.NodeID ||
		q.Source.IsValid() || q.Kind != IdleKeepalive || f.plan.ValidUntil != q.Local.ValidUntil {
		t.Fatalf("wrong peer check: %+v", q)
	}
	if err := p.RunDue(ctx); err != nil || len(f.calls) != 1 {
		t.Fatalf("duplicate slot replay: %v", err)
	}
	stats := p.Stats(IdleExitToEntry)
	if !stats.Healthy || stats.Attempts != 1 || stats.Failures != 1 || stats.Recoveries != 1 ||
		stats.LastFailureReason != IdleFailurePermit || !stats.LastRecovery.Equal(f.now) ||
		!stats.LastSuccess.Equal(f.now) || stats.LastLatency != 25*time.Millisecond {
		t.Fatalf("bad directional recovery statistics: %+v", stats)
	}
}

func TestNativeGREIdleDirectionalLossAndRecovery(t *testing.T) {
	f := newIdleFixture(t)
	policy := DefaultIdleProbePolicy()
	policy.Directions = []IdleProbeDirection{IdleExitToEntry, IdleEntryToExit}
	policy.Interval = 12 * time.Second
	p := f.prober(t, policy)
	// Loss of protocol 47 in one direction with authenticated transport alive.
	f.change = func(q IdleProbeRequest, r *IdleProbeReport) error {
		if q.Direction == IdleEntryToExit {
			r.Protocol47, r.Received = false, 0
		}
		return nil
	}
	f.advance(policy.Interval)
	if err := p.RunDue(t.Context()); !errors.Is(err, ErrIdleProbePath) || len(f.calls) != 2 {
		t.Fatalf("expected directional loss after both attempts: %v", err)
	}
	out, in := p.Stats(IdleExitToEntry), p.Stats(IdleEntryToExit)
	if !out.Healthy || out.Received != 2 || out.Failures != 0 ||
		in.Healthy || in.Sent-in.Received != 2 || in.LastFailureReason != IdleFailurePath {
		t.Fatalf("loss crossed directional accounting: exit=%+v entry=%+v", out, in)
	}
	f.change = nil
	f.advance(policy.Interval)
	if err := p.RunDue(t.Context()); err != nil || len(f.calls) != 4 {
		t.Fatalf("path did not recover: %v", err)
	}
	in = p.Stats(IdleEntryToExit)
	if !in.Healthy || in.Recoveries != 1 || in.Sent != 4 || in.Received != 2 || in.Bytes != 160 {
		t.Fatalf("recovery lost historical counters: %+v", in)
	}
}

func TestNativeGREIdleFirstAndRepeatAfterTenMinutes(t *testing.T) {
	f := newIdleFixture(t)
	p := f.prober(t, DefaultIdleProbePolicy())
	source := f.plan.Policies[0].Source
	ctx := t.Context()
	for range 9 {
		f.advance(time.Minute)
		if err := p.RunDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.CheckAfterIdle(ctx, source); !errors.Is(err, ErrIdleProbeIncomplete) {
		t.Fatalf("nine minute window: %v", err)
	}
	f.advance(time.Minute)
	result, err := p.CheckAfterIdle(ctx, source)
	if err != nil || len(f.calls) != 11 || result.First.ID == result.Repeat.ID ||
		result.First.Kind != IdleFirst || result.Repeat.Kind != IdleRepeat ||
		result.First.ObservedSNAT != f.plan.Policies[0].SNAT || !result.Repeat.UDPEcho || !result.First.HTTPS {
		t.Fatalf("first/repeat request evidence: %+v %v", result, err)
	}
	for _, q := range f.calls[:9] {
		if q.Kind != IdleKeepalive {
			t.Fatal("the 10-minute window contained a synthetic client request")
		}
	}
	if _, err := p.CheckAfterIdle(ctx, source); !errors.Is(err, ErrIdleProbeIncomplete) || len(f.calls) != 11 {
		t.Fatalf("used same idle window for another first request: %v", err)
	}
	if p.Stats(IdleExitToEntry).Attempts != 9 || p.Stats(IdleEntryToExit).Attempts != 2 {
		t.Fatal("first and repeat were not counted independently from exit keepalives")
	}
}

func TestNativeGREIdleFailsWithoutContinuityOrAccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		breakPath func(*idleFixture)
		want      error
	}{
		{"previous permit expired", func(f *idleFixture) { f.plan.ValidUntil = f.now }, ErrIdleProbePermit},
		{"pair no longer approved", func(f *idleFixture) { f.admission.Pair.Approved = false }, ErrIdleProbePermit},
		{"generation changed", func(f *idleFixture) { f.admission.Exit.Generation = uuid.UUID{15: 92} }, ErrIdleProbePermit},
		{"not active", func(f *idleFixture) { f.status = Revoking }, ErrIdleProbePermit},
		{"unproven continuity", func(f *idleFixture) { f.since = time.Time{} }, ErrIdleProbeIncomplete},
		{"continuity gap", func(f *idleFixture) { f.since = f.now.Add(-9 * time.Minute) }, ErrIdleProbeIncomplete},
		{"recent client traffic", func(f *idleFixture) { f.last = f.now.Add(-time.Second) }, ErrIdleProbeIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIdleFixture(t)
			p := f.prober(t, DefaultIdleProbePolicy())
			f.advance(NativeGREIdleWindow)
			tc.breakPath(f)
			if _, err := p.CheckAfterIdle(t.Context(), f.plan.Policies[0].Source); !errors.Is(err, tc.want) || len(f.calls) != 0 {
				t.Fatalf("wanted %v without any probe, got %v with %d calls", tc.want, err, len(f.calls))
			}
		})
	}
}

func TestNativeGREIdleFirstFailureDoesNotWarmAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*idleFixture, *IdleProbeReport)
		want error
	}{
		{"wrong SNAT", func(_ *idleFixture, r *IdleProbeReport) { r.ObservedSNAT = netip.MustParseAddr("198.51.100.32") }, ErrIdleProbePath},
		{"lost UDP", func(_ *idleFixture, r *IdleProbeReport) { r.UDPEcho = false }, ErrIdleProbePath},
		{"lost HTTPS", func(_ *idleFixture, r *IdleProbeReport) { r.HTTPS = false }, ErrIdleProbePath},
		{"first response after expiry", func(f *idleFixture, _ *IdleProbeReport) { f.now = f.plan.ValidUntil }, ErrIdleProbePermit},
		{"permit replaced during probe", func(f *idleFixture, _ *IdleProbeReport) { f.advance(time.Second) }, ErrIdleProbePermit},
		{"concurrent client request", func(f *idleFixture, _ *IdleProbeReport) { f.last = f.now.Add(time.Millisecond); f.now = f.last }, ErrIdleProbePermit},
		{"receipt exceeds budget", func(_ *idleFixture, r *IdleProbeReport) { r.Bytes = 4097 }, ErrIdleProbeEvidence},
		{"incorrect peer receipt", func(_ *idleFixture, r *IdleProbeReport) { r.Peer.Generation = uuid.UUID{15: 91} }, ErrIdleProbeEvidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIdleFixture(t)
			p := f.prober(t, DefaultIdleProbePolicy())
			f.advance(NativeGREIdleWindow)
			f.change = func(_ IdleProbeRequest, r *IdleProbeReport) error { tc.edit(f, r); return nil }
			source := f.plan.Policies[0].Source
			if _, err := p.CheckAfterIdle(t.Context(), source); !errors.Is(err, tc.want) || len(f.calls) != 1 || f.calls[0].Kind != IdleFirst {
				t.Fatalf("expected only the failed first check: %v (%d calls)", err, len(f.calls))
			}
			f.change = nil
			f.advance(time.Second)
			if _, err := p.CheckAfterIdle(t.Context(), source); !errors.Is(err, ErrIdleProbeIncomplete) || len(f.calls) != 1 {
				t.Fatalf("an ambiguous first check permitted an immediate retry: %v", err)
			}
		})
	}
}

func TestNativeGREIdleBudgetAndConcurrency(t *testing.T) {
	f := newIdleFixture(t)
	policy := DefaultIdleProbePolicy()
	policy.MaxBytesPerProbe, policy.MaxBytesPerSlot = 128, 256
	p := f.prober(t, policy)
	f.advance(NativeGREIdleWindow)
	f.change = func(_ IdleProbeRequest, _ *IdleProbeReport) error {
		if err := p.RunDue(t.Context()); !errors.Is(err, ErrIdleProbeBusy) {
			t.Fatalf("parallel probe was admitted: %v", err)
		}
		return errors.New("agent did not return a receipt")
	}
	if err := p.RunDue(t.Context()); !errors.Is(err, ErrIdleProbePath) {
		t.Fatal(err)
	}
	if _, err := p.CheckAfterIdle(t.Context(), f.plan.Policies[0].Source); !errors.Is(err, ErrIdleProbeBudget) || len(f.calls) != 1 {
		t.Fatalf("ambiguous check did not consume its reservation: %v", err)
	}
	if got := p.Stats(IdleEntryToExit); got.Skipped != 1 || got.Attempts != 0 {
		t.Fatalf("budget-only refusal counted as a network attempt: %+v", got)
	}
	f.advance(policy.Interval)
	f.change = nil
	if _, err := p.CheckAfterIdle(t.Context(), f.plan.Policies[0].Source); err != nil {
		t.Fatalf("budget failed to reset: %v", err)
	}
	if got := []IdleProbeKind{f.calls[0].Kind, f.calls[1].Kind, f.calls[2].Kind}; !slices.Equal(got, []IdleProbeKind{IdleKeepalive, IdleFirst, IdleRepeat}) {
		t.Fatalf("unexpected schedule: %v", got)
	}
}

func TestNativeGREIdlePolicyBounds(t *testing.T) {
	for _, edit := range []func(*IdleProbePolicy){
		func(p *IdleProbePolicy) { p.Directions = nil },
		func(p *IdleProbePolicy) { p.Directions = []IdleProbeDirection{IdleExitToEntry, IdleExitToEntry} },
		func(p *IdleProbePolicy) { p.Interval = time.Second },
		func(p *IdleProbePolicy) { p.Timeout = time.Minute },
		func(p *IdleProbePolicy) { p.MaxBytesPerSlot = 65 * 1024 },
		func(p *IdleProbePolicy) { p.MaxBytesPerProbe = 0 },
	} {
		f := newIdleFixture(t)
		policy := DefaultIdleProbePolicy()
		edit(&policy)
		_, err := NewIdleProber(f.plan.LinkID, f.plan.PairID, policy, f.read,
			idleAgentFunc(func(context.Context, IdleProbeRequest) (IdleProbeReport, error) {
				t.Fatal("invalid policy sent a probe")
				return IdleProbeReport{}, nil
			}), func() time.Time { return f.now })
		if !errors.Is(err, ErrIdleProbePolicy) {
			t.Fatalf("accepted invalid idle policy: %+v", policy)
		}
	}
}
