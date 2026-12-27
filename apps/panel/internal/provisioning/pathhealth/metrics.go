package pathhealth

import (
	"errors"
	"math/bits"
	"slices"
	"time"
)

const (
	DefaultMetricsWindow = 5 * time.Minute
	MaxMetricsWindow     = time.Hour
	MaxMetricSamples     = 256
)

var (
	ErrMetricsWindow   = errors.New("measurement is outside the current path health window")
	ErrMetricsLimit    = errors.New("path health measurement limit reached")
	ErrMetricsOverflow = errors.New("path health measurement total overflow")
)

// MetricSample is collected for one accepted observation. Nil means missing;
// a pointer to zero is a measurement. Packets and TCPRetransmits are per-run
// deltas. CPU is in basis points and rates are in bits per second.
type MetricSample struct {
	Latency        *time.Duration
	Packets        *PacketCounts
	TCPRetransmits *uint64
	RateBPS        *uint64
	CPUBasisPoints *uint64
	RAMBytes       *uint64
}

type PacketCounts struct {
	Sent, Lost uint64
}

type LatencySummary struct {
	Samples  int
	P50, P95 time.Duration
}

type LossSummary struct {
	Samples int
	PacketCounts
	// Nil when no packets were sent. Zero means measured zero loss.
	BasisPoints *uint64
}

type CounterSummary struct {
	Samples int
	Total   uint64
}

type GaugeSummary struct {
	Samples   int
	Mean, Max uint64
}

// MetricSummary contains one aligned window [Start, End) from a single Path,
// Point and Stage. Nil fields mean no valid sample of that measurement.
type MetricSummary struct {
	Path                              Path
	Point                             Point
	Stage                             Stage
	Start, End                        time.Time
	Samples                           int
	AtCapacity                        bool
	Latency                           *LatencySummary
	Loss                              *LossSummary
	TCPRetransmits                    *CounterSummary
	RateBPS, CPUBasisPoints, RAMBytes *GaugeSummary
}

type metricGauge struct {
	count    int
	sum, max uint64
}

type metricWindow struct {
	start                       time.Time
	lastRun                     uint64
	samples                     int
	latencies                   []time.Duration
	packets                     PacketCounts
	packetSamples               int
	retransmits, rate, cpu, ram metricGauge
}

// RecordMetrics attaches diagnostics to the latest observation accepted by
// Apply for this exact point and stage. Call after Apply and before the next
// observation for that point and stage. A measurement is consumed once.
// Missing, rejected, or overflowing metrics cannot affect eligibility.
func (e *Engine) RecordMetrics(o Observation, sample MetricSample, now time.Time) error {
	if o.Path != e.path || o.Stage >= stageCount || now.IsZero() || now.Before(e.entry.lastUpdate) {
		return ErrInvalid
	}
	state := &e.stages[o.Stage]
	last, found := state.cursors[o.PointID]
	if !found || last.run != o.RunID || !last.observedAt.Equal(o.ObservedAt) {
		return ErrSequence
	}
	start := now.UTC().Truncate(e.policy.MetricsWindow)
	if o.ObservedAt.Before(start) || o.ObservedAt.After(now) {
		return ErrMetricsWindow
	}
	window := state.metrics[o.PointID]
	if window.start.After(start) {
		return ErrMetricsWindow
	}
	if !window.start.Equal(start) {
		window = metricWindow{start: start}
	}
	if o.RunID <= window.lastRun {
		return ErrSequence
	}
	if window.samples == MaxMetricSamples {
		return ErrMetricsLimit
	}
	if err := window.add(sample, o.RunID); err != nil {
		return err
	}
	if state.metrics == nil {
		state.metrics = make(map[string]metricWindow)
	}
	state.metrics[o.PointID] = window
	return nil
}

func (w *metricWindow) add(s MetricSample, run uint64) error {
	if s.Latency == nil && s.Packets == nil && s.TCPRetransmits == nil && s.RateBPS == nil &&
		s.CPUBasisPoints == nil && s.RAMBytes == nil {
		return ErrInvalid
	}
	if s.Latency != nil && (*s.Latency < 0 || *s.Latency > 24*time.Hour) ||
		s.Packets != nil && s.Packets.Lost > s.Packets.Sent ||
		s.CPUBasisPoints != nil && *s.CPUBasisPoints > 10000 {
		return ErrInvalid
	}
	if s.Packets != nil {
		sent, carrySent := bits.Add64(w.packets.Sent, s.Packets.Sent, 0)
		lost, carryLost := bits.Add64(w.packets.Lost, s.Packets.Lost, 0)
		if carrySent != 0 || carryLost != 0 {
			return ErrMetricsOverflow
		}
		w.packets, w.packetSamples = PacketCounts{Sent: sent, Lost: lost}, w.packetSamples+1
	}
	for _, m := range []struct {
		gauge *metricGauge
		value *uint64
	}{{&w.retransmits, s.TCPRetransmits}, {&w.rate, s.RateBPS}, {&w.cpu, s.CPUBasisPoints}, {&w.ram, s.RAMBytes}} {
		if m.value != nil && !m.gauge.add(*m.value) {
			return ErrMetricsOverflow
		}
	}
	if s.Latency != nil {
		w.latencies = append(w.latencies, *s.Latency)
	}
	w.lastRun, w.samples = run, w.samples+1
	return nil
}

func (g *metricGauge) add(value uint64) bool {
	sum, carry := bits.Add64(g.sum, value, 0)
	if carry != 0 {
		return false
	}
	g.sum, g.max, g.count = sum, max(g.max, value), g.count+1
	return true
}

func (g metricGauge) summary() *GaugeSummary {
	if g.count == 0 {
		return nil
	}
	return &GaugeSummary{Samples: g.count, Mean: g.sum / uint64(g.count), Max: g.max}
}

// Metrics returns only the window containing now. Past windows are not
// exposed even if no new metrics have arrived. Percentiles use nearest rank.
func (e *Engine) Metrics(pointID string, stage Stage, now time.Time) (MetricSummary, error) {
	point, found := e.points[pointID]
	if !found || stage >= stageCount || now.IsZero() {
		return MetricSummary{}, ErrInvalid
	}
	if now.Before(e.entry.lastUpdate) {
		now = e.entry.lastUpdate
	}
	start := now.UTC().Truncate(e.policy.MetricsWindow)
	out := MetricSummary{Path: e.path, Point: point, Stage: stage, Start: start, End: start.Add(e.policy.MetricsWindow)}
	w := e.stages[stage].metrics[pointID]
	if !w.start.Equal(start) {
		return out, nil
	}
	out.Samples, out.AtCapacity = w.samples, w.samples == MaxMetricSamples
	if n := len(w.latencies); n > 0 {
		latencies := slices.Clone(w.latencies)
		slices.Sort(latencies)
		out.Latency = &LatencySummary{Samples: n, P50: latencies[(50*n+99)/100-1], P95: latencies[(95*n+99)/100-1]}
	}
	if w.packetSamples > 0 {
		out.Loss = &LossSummary{Samples: w.packetSamples, PacketCounts: w.packets}
		if w.packets.Sent > 0 {
			hi, lo := bits.Mul64(w.packets.Lost, 10000)
			ratio, _ := bits.Div64(hi, lo, w.packets.Sent)
			out.Loss.BasisPoints = &ratio
		}
	}
	if w.retransmits.count > 0 {
		out.TCPRetransmits = &CounterSummary{Samples: w.retransmits.count, Total: w.retransmits.sum}
	}
	out.RateBPS, out.CPUBasisPoints, out.RAMBytes = w.rate.summary(), w.cpu.summary(), w.ram.summary()
	return out, nil
}
