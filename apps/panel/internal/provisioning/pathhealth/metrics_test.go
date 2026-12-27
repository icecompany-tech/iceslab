package pathhealth

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func metricObservation(t *testing.T, f *fixture, stage Stage, first, second Verdict) Round {
	t.Helper()
	round := f.round(stage, first, second)
	if err := f.engine.Apply(round, f.now); err != nil {
		t.Fatal(err)
	}
	return round
}

func pointMetrics(t *testing.T, f *fixture, point string, stage Stage) MetricSummary {
	t.Helper()
	got, err := f.engine.Metrics(point, stage, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMetricsWindowSummaryAndMissingValues(t *testing.T) {
	f := newFixture(t, time.Minute)
	for i, value := range []time.Duration{0, 9 * time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 20 * time.Millisecond} {
		round := metricObservation(t, &f, ClientFirst, Healthy, Healthy)
		sample := MetricSample{Latency: &value}
		switch i {
		case 0:
			sample.Packets = &PacketCounts{Sent: 1, Lost: 1}
			sample.TCPRetransmits = new(uint64(0))
			sample.RateBPS = new(uint64(0))
			sample.CPUBasisPoints = new(uint64(0))
			sample.RAMBytes = new(uint64(0))
		case 1:
			sample.Packets = &PacketCounts{Sent: 9, Lost: 0}
			sample.TCPRetransmits = new(uint64(10))
			sample.RateBPS = new(uint64(800))
			sample.CPUBasisPoints = new(uint64(10000))
			sample.RAMBytes = new(uint64(12))
		}
		if err := f.engine.RecordMetrics(round.Observations[0], sample, f.now); err != nil {
			t.Fatal(err)
		}
	}
	s := pointMetrics(t, &f, "first", ClientFirst)
	if s.Path != f.engine.path || s.Point.ID != "first" || s.Point.Network != "network-a" || s.Stage != ClientFirst ||
		s.Samples != 5 || s.AtCapacity || s.End.Sub(s.Start) != DefaultMetricsWindow ||
		!reflect.DeepEqual(s.Latency, &LatencySummary{Samples: 5, P50: 5 * time.Millisecond, P95: 20 * time.Millisecond}) ||
		!reflect.DeepEqual(s.Loss, &LossSummary{Samples: 2, PacketCounts: PacketCounts{Sent: 10, Lost: 1}, BasisPoints: new(uint64(1000))}) ||
		!reflect.DeepEqual(s.TCPRetransmits, &CounterSummary{Samples: 2, Total: 10}) ||
		!reflect.DeepEqual(s.RateBPS, &GaugeSummary{Samples: 2, Mean: 400, Max: 800}) ||
		!reflect.DeepEqual(s.CPUBasisPoints, &GaugeSummary{Samples: 2, Mean: 5000, Max: 10000}) ||
		!reflect.DeepEqual(s.RAMBytes, &GaugeSummary{Samples: 2, Mean: 6, Max: 12}) {
		t.Fatalf("incorrect one-point aggregate: %+v", s)
	}
	*s.Loss.BasisPoints = 0
	s.RateBPS.Mean = 1
	again := pointMetrics(t, &f, "first", ClientFirst)
	if *again.Loss.BasisPoints != 1000 || again.RateBPS.Mean != 400 {
		t.Fatal("returned metrics share mutable state")
	}
	empty := pointMetrics(t, &f, "second", ClientFirst)
	if empty.Samples != 0 || empty.Latency != nil || empty.Loss != nil || empty.TCPRetransmits != nil ||
		empty.RateBPS != nil || empty.CPUBasisPoints != nil || empty.RAMBytes != nil {
		t.Fatalf("missing was represented as zero: %+v", empty)
	}
	r := metricObservation(t, &f, Tunnel, Healthy, Healthy)
	if err := f.engine.RecordMetrics(r.Observations[1], MetricSample{Packets: &PacketCounts{}, Latency: new(time.Duration(0))}, f.now); err != nil {
		t.Fatal(err)
	}
	zero := pointMetrics(t, &f, "second", Tunnel)
	if zero.Loss == nil || zero.Loss.Samples != 1 || zero.Loss.BasisPoints != nil ||
		zero.Latency == nil || zero.Latency.P50 != 0 || zero.Latency.P95 != 0 {
		t.Fatalf("measured zeros or missing denominator lost: %+v", zero)
	}
}

func TestMetricsScopeReplayAndWindowRollover(t *testing.T) {
	f := newFixture(t, time.Minute)
	first := metricObservation(t, &f, ClientFirst, Healthy, Healthy)
	repeat := metricObservation(t, &f, ClientRepeat, Healthy, Healthy)
	update := func(o Observation, rate uint64) error {
		return f.engine.RecordMetrics(o, MetricSample{RateBPS: &rate}, f.now)
	}
	if err := update(first.Observations[0], 100); err != nil {
		t.Fatal(err)
	}
	if err := update(first.Observations[1], 200); err != nil {
		t.Fatal(err)
	}
	if err := update(repeat.Observations[0], 300); err != nil {
		t.Fatal(err)
	}
	if err := update(first.Observations[0], 900); !errors.Is(err, ErrSequence) {
		t.Fatalf("duplicate metric accepted: %v", err)
	}
	foreign := first.Observations[0]
	foreign.Path.Version = "check-v3"
	if err := update(foreign, 900); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign version accepted: %v", err)
	}
	foreign = first.Observations[0]
	foreign.Path.Network = "other-asn"
	if err := update(foreign, 900); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign path accepted: %v", err)
	}
	foreign = first.Observations[0]
	foreign.Stage = DNS
	if err := update(foreign, 900); !errors.Is(err, ErrSequence) {
		t.Fatalf("foreign stage accepted: %v", err)
	}
	if got := pointMetrics(t, &f, "first", ClientFirst); got.RateBPS.Mean != 100 {
		t.Fatalf("first point/first request polluted: %+v", got)
	}
	if got := pointMetrics(t, &f, "second", ClientFirst); got.RateBPS.Mean != 200 {
		t.Fatalf("second point polluted: %+v", got)
	}
	if got := pointMetrics(t, &f, "first", ClientRepeat); got.RateBPS.Mean != 300 {
		t.Fatalf("repeat request polluted: %+v", got)
	}
	f.now = pointMetrics(t, &f, "first", ClientFirst).End
	if err := update(first.Observations[0], 900); !errors.Is(err, ErrMetricsWindow) {
		t.Fatalf("cross-window observation accepted: %v", err)
	}
	if got := pointMetrics(t, &f, "first", ClientFirst); got.Samples != 0 || got.RateBPS != nil {
		t.Fatalf("previous window leaked at its endpoint: %+v", got)
	}
	latest := metricObservation(t, &f, ClientFirst, Healthy, Healthy)
	if err := update(latest.Observations[0], 400); err != nil {
		t.Fatal(err)
	}
	if got := pointMetrics(t, &f, "first", ClientFirst); got.Samples != 1 || got.RateBPS.Mean != 400 {
		t.Fatalf("window did not reset: %+v", got)
	}
}

func TestMetricsValidationAndOverflowAreAtomic(t *testing.T) {
	f := newFixture(t, time.Minute)
	r := metricObservation(t, &f, Entry, Unavailable, Unavailable)
	if err := f.engine.RecordMetrics(r.Observations[0], MetricSample{
		Packets:        &PacketCounts{Sent: math.MaxUint64, Lost: math.MaxUint64},
		TCPRetransmits: new(uint64(math.MaxUint64)),
		RateBPS:        new(uint64(math.MaxUint64)),
	}, f.now); err != nil {
		t.Fatal(err)
	}
	r = metricObservation(t, &f, Entry, Unavailable, Unavailable)
	before := pointMetrics(t, &f, "first", Entry)
	eligibility := f.engine.Snapshot(f.now)
	for _, tc := range []struct {
		sample MetricSample
		want   error
	}{
		{MetricSample{}, ErrInvalid},
		{MetricSample{Latency: new(-time.Second)}, ErrInvalid},
		{MetricSample{Latency: new(25 * time.Hour)}, ErrInvalid},
		{MetricSample{Packets: &PacketCounts{Sent: 0, Lost: 1}}, ErrInvalid},
		{MetricSample{CPUBasisPoints: new(uint64(10001))}, ErrInvalid},
		{MetricSample{Packets: &PacketCounts{Sent: 1}}, ErrMetricsOverflow},
		{MetricSample{Packets: &PacketCounts{}, TCPRetransmits: new(uint64(1))}, ErrMetricsOverflow},
		{MetricSample{Latency: new(time.Second), TCPRetransmits: new(uint64(0)), RateBPS: new(uint64(1))}, ErrMetricsOverflow},
	} {
		if err := f.engine.RecordMetrics(r.Observations[0], tc.sample, f.now); !errors.Is(err, tc.want) {
			t.Fatalf("invalid sample: got %v, want %v", err, tc.want)
		}
		if got := pointMetrics(t, &f, "first", Entry); !reflect.DeepEqual(got, before) {
			t.Fatal("rejected metric changed the window")
		}
	}
	if err := f.engine.RecordMetrics(r.Observations[0], MetricSample{Packets: &PacketCounts{}, RAMBytes: new(uint64(0))}, f.now); err != nil {
		t.Fatalf("corrected sample could not reuse its run: %v", err)
	}
	got := pointMetrics(t, &f, "first", Entry)
	if got.Samples != 2 || *got.Loss.BasisPoints != 10000 || got.TCPRetransmits.Total != math.MaxUint64 || got.RAMBytes.Mean != 0 {
		t.Fatalf("large and zero values were not preserved: %+v", got)
	}
	if !reflect.DeepEqual(eligibility, f.engine.Snapshot(f.now)) {
		t.Fatal("metrics changed eligibility or observation history")
	}
}

func TestMetricsCapacityAndNoEligibilityEffect(t *testing.T) {
	f := newFixture(t, time.Minute)
	for i := range MaxMetricSamples + 1 {
		r := metricObservation(t, &f, EntryLoad, Healthy, Healthy)
		err := f.engine.RecordMetrics(r.Observations[0], MetricSample{CPUBasisPoints: new(uint64(10000)), RAMBytes: new(uint64(500))}, f.now)
		if i < MaxMetricSamples && err != nil || i == MaxMetricSamples && !errors.Is(err, ErrMetricsLimit) {
			t.Fatalf("sample %d: %v", i, err)
		}
	}
	got := pointMetrics(t, &f, "first", EntryLoad)
	if got.Samples != MaxMetricSamples || !got.AtCapacity ||
		got.CPUBasisPoints.Mean != 10000 || f.engine.Snapshot(f.now).BlockNewAssignments {
		t.Fatalf("diagnostic capacity or eligibility changed unexpectedly: %+v", got)
	}
}
