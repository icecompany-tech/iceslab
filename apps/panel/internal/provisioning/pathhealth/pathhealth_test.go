package pathhealth

import (
	"errors"
	"math"
	"net/netip"
	"reflect"
	"testing"
	"time"
)

type fixture struct {
	engine   *Engine
	now      time.Time
	sequence uint64
}

func newFixture(t *testing.T, maxAge time.Duration) fixture {
	t.Helper()
	path := Path{Network: "client-asn", Entry: "entry-a", Exit: "exit-b", Transport: "vless", Service: "video",
		Version: "check-v2", IP: netip.MustParseAddr("192.0.2.9")}
	p := Policy{MaxAge: maxAge, MinRatePercent: 60, Points: []Point{
		{ID: "first", Network: "network-a", ControlID: "control-a"},
		{ID: "first-alias", Network: "network-a", ControlID: "control-a-alt"},
		{ID: "second", Network: "network-b", ControlID: "control-b"},
	}}
	e, err := New(path, p)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{engine: e, now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (f *fixture) round(stage Stage, values ...Verdict) Round {
	f.sequence++
	f.now = f.now.Add(time.Second)
	r := Round{Stage: stage, Sequence: f.sequence, ObservedAt: f.now}
	for i, v := range values {
		id := []string{"first", "second", "first-alias"}[i]
		point := f.engine.points[id]
		r.Observations = append(r.Observations, Observation{
			PointID: id, RunID: f.sequence, Path: f.engine.path, Stage: stage,
			ObservedAt: f.now, Result: v, Control: Control{ID: point.ControlID, ObservedAt: f.now, Result: Healthy},
		})
	}
	return r
}

func (f *fixture) apply(t *testing.T, stage Stage, values ...Verdict) StageView {
	t.Helper()
	r := f.round(stage, values...)
	if err := f.engine.Apply(r, f.now); err != nil {
		t.Fatal(err)
	}
	return f.engine.Snapshot(f.now).Stages[stage]
}

func TestPathHealthEvidenceMatrix(t *testing.T) {
	for _, tc := range []struct {
		name     string
		values   []Verdict
		change   func(*Round)
		want     Verdict
		reason   Reason
		networks int
	}{
		{"fresh agreement", []Verdict{Healthy, Healthy}, nil, Healthy, "", 2},
		{"confirmed failure", []Verdict{Unavailable, Unavailable}, nil, Unavailable, PathUnavailable, 2},
		{"confirmed degradation", []Verdict{Degraded, Degraded}, nil, Degraded, PathDegraded, 2},
		{"mixed results", []Verdict{Healthy, Unavailable}, nil, Unknown, Disagreement, 2},
		{"different failure grades", []Verdict{Degraded, Unavailable}, nil, Unknown, Disagreement, 2},
		{"one point", []Verdict{Unavailable}, nil, Unknown, Insufficient, 1},
		{"unknown point", []Verdict{Unavailable, Unknown}, nil, Unknown, Insufficient, 1},
		{"no points", nil, nil, Unknown, Insufficient, 0},
		{"same failure domain aliases", []Verdict{Unavailable, Unknown, Unavailable}, nil, Unknown, Insufficient, 1},
		{"third point disagrees", []Verdict{Healthy, Healthy, Unavailable}, nil, Unknown, Disagreement, 2},
		{"control failed", []Verdict{Unavailable, Unavailable}, func(r *Round) { r.Observations[0].Control.Result = Unavailable }, Unknown, ControlUnavailable, 1},
		{"control missing", []Verdict{Healthy, Healthy}, func(r *Round) { r.Observations[0].Control = Control{} }, Unknown, ControlUnavailable, 1},
		{"control stale", []Verdict{Unavailable, Unavailable}, func(r *Round) { r.Observations[0].Control.ObservedAt = r.ObservedAt.Add(-time.Minute) }, Unknown, ControlUnavailable, 1},
		{"path evidence stale", []Verdict{Unavailable, Unavailable}, func(r *Round) { r.Observations[0].ObservedAt = r.ObservedAt.Add(-time.Minute) }, Unknown, Insufficient, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, time.Minute)
			r := f.round(ClientFirst, tc.values...)
			if tc.change != nil {
				tc.change(&r)
			}
			if err := f.engine.Apply(r, f.now); err != nil {
				t.Fatal(err)
			}
			got := f.engine.Snapshot(f.now).Stages[ClientFirst]
			if got.Verdict != tc.want || got.Reason != tc.reason || got.IndependentNetworks != tc.networks || got.Restricted {
				t.Fatalf("stage=%+v, want %s %s %d networks", got, tc.want, tc.reason, tc.networks)
			}
		})
	}
}

func TestPathHealthHysteresisAndCooldown(t *testing.T) {
	f := newFixture(t, 20*time.Minute)
	for range 2 {
		if f.apply(t, ClientFirst, Unavailable, Unavailable).Restricted {
			t.Fatal("restricted before third failure")
		}
	}
	if got := f.apply(t, ClientFirst, Unavailable, Healthy); got.Failures != 0 || got.Restricted {
		t.Fatalf("mixed evidence did not reset streak: %+v", got)
	}
	for range 3 {
		f.apply(t, ClientFirst, Unavailable, Unavailable)
	}
	blocked := f.engine.Snapshot(f.now)
	if !blocked.BlockNewAssignments || blocked.EntryDraining {
		t.Fatalf("wrong restriction: %+v", blocked)
	}
	switched := f.now
	for range 3 {
		if !f.apply(t, ClientFirst, Healthy, Healthy).Restricted {
			t.Fatal("returned before cooldown")
		}
	}
	if !f.engine.Snapshot(switched.Add(cooldown)).BlockNewAssignments {
		t.Fatal("snapshot alone changed the decision")
	}
	f.now = switched.Add(cooldown - time.Second)
	if f.apply(t, ClientFirst, Healthy, Healthy).Restricted {
		t.Fatal("fresh quorum did not restore at cooldown boundary")
	}
	restored := f.now
	for range 3 {
		if f.apply(t, ClientFirst, Unavailable, Unavailable).Restricted {
			t.Fatal("flapped back inside cooldown")
		}
	}
	f.now = restored.Add(cooldown - time.Second)
	if !f.apply(t, ClientFirst, Unavailable, Unavailable).Restricted {
		t.Fatal("fresh failures did not restrict after cooldown")
	}
}

func TestPathHealthFreshnessAndStageIsolation(t *testing.T) {
	f := newFixture(t, time.Minute)
	for range 3 {
		f.apply(t, Agent, Unavailable, Unavailable)
		f.apply(t, HTTPS, Healthy, Healthy)
		f.apply(t, ClientRepeat, Healthy, Healthy)
	}
	out := f.engine.Snapshot(f.now)
	if out.BlockNewAssignments || out.Stages[ClientFirst].Verdict != Unknown || out.Stages[Agent].Verdict != Unavailable {
		t.Fatal("diagnostics were promoted to path proof")
	}
	for range 2 {
		f.apply(t, Tunnel, Unavailable, Unavailable)
	}
	view := f.engine.Snapshot(f.now.Add(time.Minute)).Stages[Tunnel]
	if view.Verdict != Stale || view.Failures != 0 || view.LastFailure != PathUnavailable || len(view.History) != 2 {
		t.Fatalf("stale evidence: %+v", view)
	}
	f.now = f.now.Add(time.Minute)
	if got := f.apply(t, Tunnel, Unavailable, Unavailable); got.Failures != 1 || got.Restricted {
		t.Fatal("expired streak restricted path")
	}
	for range 2 {
		f.apply(t, Tunnel, Unavailable, Unavailable)
	}
	if !f.engine.Snapshot(f.now.Add(time.Minute)).BlockNewAssignments {
		t.Fatal("expiry silently cleared a restriction")
	}
	if got := f.engine.Snapshot(f.now).Stages[Entry]; got.Verdict != Unknown {
		t.Fatalf("tunnel polluted entry: %+v", got)
	}
}

func TestPathHealthRejectsForeignDuplicateAndHistoricalEvidenceAtomically(t *testing.T) {
	f := newFixture(t, time.Minute)
	r := f.round(Entry, Unavailable, Unavailable)
	if err := f.engine.Apply(r, f.now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Round)
		want   error
	}{
		{"same round", func(next *Round) { *next = r }, ErrSequence},
		{"same timestamp", func(next *Round) { next.ObservedAt = r.ObservedAt }, ErrSequence},
		{"replayed run", func(next *Round) { next.Observations[0].RunID = r.Observations[0].RunID }, ErrSequence},
		{"replayed control", func(next *Round) { next.Observations[1].Control = r.Observations[1].Control }, ErrSequence},
		{"old timestamp new run", func(next *Round) { next.Observations[1].ObservedAt = r.Observations[1].ObservedAt }, ErrSequence},
		{"same point twice", func(next *Round) { next.Observations[1] = next.Observations[0] }, ErrSequence},
		{"foreign network scope", func(next *Round) { next.Observations[1].Path.Network = "other-asn" }, ErrInvalid},
		{"other version", func(next *Round) { next.Observations[1].Path.Version = "older" }, ErrInvalid},
		{"other SNAT", func(next *Round) { next.Observations[1].Path.IP = netip.MustParseAddr("192.0.2.10") }, ErrInvalid},
		{"different stage", func(next *Round) { next.Observations[1].Stage = Tunnel }, ErrInvalid},
		{"unknown observer", func(next *Round) { next.Observations[1].PointID = "unknown" }, ErrInvalid},
		{"wrong control", func(next *Round) { next.Observations[1].Control.ID = "foreign" }, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := f.round(Entry, Unavailable, Unavailable)
			before := f.engine.Snapshot(f.now)
			tc.change(&next)
			if err := f.engine.Apply(next, f.now); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			if after := f.engine.Snapshot(f.now); !reflect.DeepEqual(after, before) {
				t.Fatal("rejected round changed state")
			}
		})
	}
	if got := f.apply(t, Entry, Unavailable, Unavailable); got.Failures != 2 || got.Restricted {
		t.Fatal("replayed evidence counted more than once")
	}
}

func TestPathHealthOverloadNeedsExplicitFreshReturn(t *testing.T) {
	f := newFixture(t, 2*time.Minute)
	if got := f.apply(t, EntryLoad, Degraded, Unknown); got.Restricted {
		t.Fatal("unconfirmed overload drained the entry")
	}
	f.apply(t, EntryLoad, Degraded, Degraded)
	got := f.engine.Snapshot(f.now)
	if !got.EntryDraining || !got.BlockNewAssignments {
		t.Fatal("confirmed overload did not drain new assignments")
	}
	drainedAt := f.now
	action := func() ManualDecision { return ManualDecision{Actor: "operator", Reason: "capacity checked", At: f.now} }
	f.apply(t, Entry, Healthy, Healthy)
	for range 3 {
		f.apply(t, EntryLoad, Healthy, Healthy)
	}
	if err := f.engine.ReturnEntry(action(), f.now); !errors.Is(err, ErrManualReturn) {
		t.Fatal("early return passed")
	}
	f.now = drainedAt.Add(cooldown)
	if err := f.engine.ReturnEntry(action(), f.now); !errors.Is(err, ErrManualReturn) {
		t.Fatal("stale return evidence passed")
	}
	f.apply(t, Entry, Healthy, Healthy)
	for range 3 {
		f.apply(t, EntryLoad, Healthy, Healthy)
	}
	if !f.engine.Snapshot(f.now).EntryDraining {
		t.Fatal("3 successes automatically reopened the overloaded entry")
	}
	if err := f.engine.ReturnEntry(ManualDecision{Actor: "operator", At: f.now}, f.now); !errors.Is(err, ErrInvalid) {
		t.Fatal("reasonless operator action accepted")
	}
	if err := f.engine.ReturnEntry(action(), f.now); err != nil {
		t.Fatal(err)
	}
	got = f.engine.Snapshot(f.now)
	if got.EntryDraining || got.BlockNewAssignments || got.LastManual != action() {
		t.Fatalf("manual return failed: %+v", got)
	}
}

func TestPathHealthManualHoldAndRateEvidence(t *testing.T) {
	f := newFixture(t, time.Minute)
	for range 3 {
		f.apply(t, Service, Unavailable, Unavailable)
	}
	blockAt := f.now
	for _, hold := range []bool{true, false} {
		action := ManualDecision{Actor: "admin", Reason: "diagnostic review", At: f.now}
		if err := f.engine.SetManualHold(hold, action, f.now); err != nil {
			t.Fatal(err)
		}
		if d := f.engine.Snapshot(f.now); d.ManualHold != hold || !d.BlockNewAssignments || d.LastManual != action {
			t.Fatalf("manual hold overrode existing restriction: %+v", d)
		}
	}
	for _, stage := range []Stage{Object, YouTubeRate} {
		r := f.round(stage, Healthy, Healthy)
		for i := range r.Observations {
			o := &r.Observations[i]
			o.RateBPS = math.MaxInt64 / 2
			o.Control.RateBPS = math.MaxInt64
			o.Baseline = &Baseline{Path: f.engine.path, Stage: stage, ObservedAt: f.now.Add(-time.Second), RateBPS: math.MaxInt64}
		}
		if err := f.engine.Apply(r, f.now); err != nil {
			t.Fatal(err)
		}
		d := f.engine.Snapshot(f.now)
		if d.Stages[stage].Verdict != Degraded || d.Stages[stage].Restricted || d.Stages[Service].ChangedAt != blockAt {
			t.Fatal("rate evidence affected unrelated eligibility or overflowed")
		}
	}
	for _, stage := range []Stage{GoogleRegion, Gemini, YouTubeStart, YouTubeSeek, YouTubeAds} {
		f.apply(t, stage, Healthy, Healthy)
	}
	view := f.engine.Snapshot(f.now)
	if view.Stages[Service].Verdict != Unavailable || !view.BlockNewAssignments {
		t.Fatal("specific service diagnostics overrode the full service path")
	}
	view.Stages[Service].History[0].Evidence[0].Network = "mutated"
	if f.engine.Snapshot(f.now).Stages[Service].History[0].Evidence[0].Network == "mutated" {
		t.Fatal("snapshot exposed mutable history")
	}
}

func TestPathHealthSlowControlDoesNotBlamePath(t *testing.T) {
	f := newFixture(t, time.Minute)
	r := f.round(Object, Healthy, Healthy)
	for i := range r.Observations {
		o := &r.Observations[i]
		o.RateBPS, o.Control.RateBPS = 100, 110
		o.Baseline = &Baseline{Path: f.engine.path, Stage: Object, ObservedAt: f.now.Add(-time.Second), RateBPS: 1000}
	}
	if err := f.engine.Apply(r, f.now); err != nil {
		t.Fatal(err)
	}
	if got := f.engine.Snapshot(f.now).Stages[Object]; got.Verdict != Healthy {
		t.Fatalf("control slowdown was attributed to the path: %+v", got)
	}
}
