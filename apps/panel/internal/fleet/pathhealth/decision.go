// Package pathhealth evaluates independent measurements of an already configured
// path. Decisions are advisory and never grant an entitlement or alter a route.
package pathhealth

import (
	"errors"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Path isolates evidence by layer, transport, destination and test version.
// Distinct properties (including different services) need separate monitors.
type Path struct {
	Layer, Entry, Transport, Exit, Service, Version string
	PublicIP                                        netip.Addr
}

// Point describes an operator-controlled probe and its trusted network.
// Multiple points in one ASN cannot establish global reachability.
type Point struct {
	ID  string
	ASN uint32
}

// Measurement comes from a trusted runner. Sequence must increase for the
// lifetime of a point on this path, even across retries and failed checks.
type Measurement struct {
	Path      Path
	Point     string
	Sequence  uint64
	At        time.Time
	ControlOK bool
	Outcome   string // pass, fail, timeout, degraded or unknown
}

// Decision describes the last measured status separately from the retained
// routing decision. BlockNew only suppresses new assignments. Existing sessions
// always drain naturally. A false value does not establish access rights.
type Decision struct {
	Status, Reason, Mode, OperatorReason string
	BlockNew                             bool
	ScopeASN                             uint32 // zero denotes the global path
	Streak                               int
	CooldownUntil, ExpiresAt             time.Time
}

type evidence struct {
	status, reason string
	at             time.Time
}

type gate struct {
	last     evidence
	blocked  bool
	cooldown time.Time
	votes    [3]time.Time
	streak   int
}

type source struct {
	asn  uint32
	last uint64
	at   time.Time
}

// Monitor is an immutable value. Persist the returned successor or replay the
// original ordered events. Each invocation must supply its trusted clock.
type Monitor struct {
	path                Path
	ttl                 time.Duration
	sources             map[string]source
	networks            map[uint32]gate
	global              gate
	updated, controlled time.Time
	round               uint64
	mode, reason        string
}

func valid(s string) bool {
	return len(s) > 0 && len(s) <= 256 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// New binds a monitor to the trusted inventory. One configured network can
// explain a local outage, but cannot switch the global gate.
func New(p Path, points []Point, ttl time.Duration) (Monitor, error) {
	if ttl <= 0 || len(points) == 0 || !p.PublicIP.IsGlobalUnicast() || p.PublicIP.IsPrivate() || p.PublicIP.Is4In6() || p.PublicIP.Zone() != "" {
		return Monitor{}, errors.New("invalid path health configuration")
	}
	for _, s := range []string{p.Layer, p.Entry, p.Transport, p.Exit, p.Service, p.Version} {
		if !valid(s) {
			return Monitor{}, errors.New("incomplete path identity")
		}
	}
	m := Monitor{path: p, ttl: ttl, mode: "auto", sources: map[string]source{}, networks: map[uint32]gate{}}
	for _, pt := range points {
		if !valid(pt.ID) || pt.ASN == 0 || m.sources[pt.ID].asn != 0 {
			return Monitor{}, errors.New("invalid or duplicate observation point")
		}
		m.sources[pt.ID] = source{asn: pt.ASN}
		m.networks[pt.ASN] = gate{}
	}
	return m, nil
}

func classify(now time.Time, ttl time.Duration, v Measurement) evidence {
	e := evidence{status: "unknown", at: v.At}
	switch {
	case !now.Before(v.At.Add(ttl)):
		e.status, e.reason = "stale", "expired"
	case !v.ControlOK:
		e.reason = "control_unavailable"
	case v.Outcome == "timeout":
		e.reason = "timeout"
	case v.Outcome == "pass":
		e.status, e.reason = "healthy", "probe_pass"
	case v.Outcome == "fail":
		e.status, e.reason = "unavailable", "probe_fail"
	case v.Outcome == "degraded":
		e.status, e.reason = "degraded", "probe_degraded"
	default:
		e.reason = "inconclusive"
	}
	return e
}

// Combine only comparable votes. One contradictory live result prevents a
// global switch. A control outage contributes no positive or negative vote.
func combine(votes []evidence, minimum int) evidence {
	result := evidence{status: "unknown", reason: "no_measurements"}
	count := 0
	for _, v := range votes {
		if v.status == "unknown" || v.status == "stale" {
			if count == 0 && (result.at.IsZero() || v.at.After(result.at)) {
				result = v
			}
			continue
		}
		if count == 0 {
			result = v
		} else {
			if result.status != v.status {
				result.status, result.reason = "degraded", "mixed_results"
			}
			if v.at.Before(result.at) {
				result.at = v.at
			}
		}
		count++
	}
	if count > 0 && count < minimum {
		result.status, result.reason = "unknown", "insufficient_networks"
	}
	return result
}

// Independent points can finish out of order. An expired vote in the middle
// breaks the whole prefix, even when the first vote has not yet expired.
func (g gate) fresh(now time.Time, ttl time.Duration) gate {
	for i := g.streak - 1; i >= 0; i-- {
		if !now.Before(g.votes[i].Add(ttl)) {
			g.streak = copy(g.votes[:], g.votes[i+1:g.streak])
			break
		}
	}
	return g
}

func (g gate) advance(now time.Time, ttl time.Duration, v evidence, automatic bool) gate {
	if !automatic || g.last.status != v.status || (v.status != "unavailable" && v.status != "healthy") {
		g.streak = 0
	}
	g.last = v
	if !automatic || (v.status != "unavailable" && v.status != "healthy") {
		return g
	}
	g = g.fresh(now, ttl)
	if g.streak == len(g.votes) {
		copy(g.votes[:], g.votes[1:])
		g.streak--
	}
	g.votes[g.streak] = v.at
	g.streak++
	want := v.status == "unavailable"
	if want != g.blocked && g.streak == len(g.votes) && !now.Before(g.cooldown) {
		g.blocked = want
		g.cooldown = now.Add(10 * time.Minute)
	}
	return g
}

// Observe consumes one complete round. A duplicate, out-of-order measurement,
// unknown point or wrong path rejects the entire round without partial votes.
// Missing points are unknown. A skipped round breaks consecutive evidence.
func (m Monitor) Observe(now time.Time, round uint64, samples []Measurement) (Monitor, error) {
	if m.ttl <= 0 || now.IsZero() || now.Before(m.updated) || round <= m.round {
		return m, errors.New("invalid or replayed health round")
	}
	next := m
	next.sources = maps.Clone(m.sources)
	next.networks = maps.Clone(m.networks)
	groups := map[uint32][]evidence{}
	for _, v := range samples {
		old, ok := m.sources[v.Point]
		if !ok || v.Path != m.path || next.sources[v.Point] != old || v.Sequence <= old.last || v.At.IsZero() || !v.At.After(old.at) || v.At.After(now) || !validOutcome(v.Outcome) {
			return m, errors.New("invalid or replayed path observation")
		}
		old.last, old.at = v.Sequence, v.At
		next.sources[v.Point] = old
		groups[old.asn] = append(groups[old.asn], classify(now, m.ttl, v))
	}
	var votes []evidence
	for _, asn := range slices.Sorted(maps.Keys(m.networks)) {
		g := m.networks[asn]
		if round != m.round+1 {
			g.streak = 0
		}
		local := combine(groups[asn], 1)
		next.networks[asn] = g.advance(now, m.ttl, local, m.mode == "auto")
		votes = append(votes, local)
	}
	if round != m.round+1 {
		next.global.streak = 0
	}
	next.global = next.global.advance(now, m.ttl, combine(votes, 2), m.mode == "auto")
	next.updated, next.round = now, round
	return next, nil
}

func validOutcome(s string) bool {
	return s == "pass" || s == "fail" || s == "degraded" || s == "timeout" || s == "unknown"
}

// Control freezes decisions or starts a drain. Automatic evaluation resumes
// only through an explicit operator action. In particular three passes cannot
// clear an overload. A new healthy round must follow the overload command.
func (m Monitor) Control(now time.Time, mode, reason string) (Monitor, error) {
	if m.ttl <= 0 || now.IsZero() || now.Before(m.updated) || !valid(reason) || (mode != "auto" && mode != "freeze" && mode != "overload") {
		return m, errors.New("invalid operator control or missing reason")
	}
	if m.mode == "overload" && mode != "overload" {
		v := m.global.last
		if mode != "auto" || v.status != "healthy" || !v.at.After(m.controlled) || !now.Before(v.at.Add(m.ttl)) {
			return m, errors.New("manual recovery requires fresh independent passes after overload")
		}
	}
	m.mode, m.reason, m.controlled, m.updated = mode, reason, now, now
	m.networks = maps.Clone(m.networks)
	m.global.streak = 0
	for asn, g := range m.networks {
		g.streak = 0
		m.networks[asn] = g
	}
	return m, nil
}

// DecisionFor returns the global decision for ASN zero or an unconfigured
// network. A local recovery cannot override a global withdrawal.
func (m Monitor) DecisionFor(now time.Time, asn uint32) Decision {
	g := m.global
	d := Decision{Mode: m.mode, OperatorReason: m.reason}
	if local, ok := m.networks[asn]; ok && !g.blocked {
		g = local
		d.ScopeASN = asn
	}
	g = g.fresh(now, m.ttl)
	d.BlockNew = g.blocked
	d.Status, d.Reason, d.CooldownUntil, d.Streak = g.last.status, g.last.reason, g.cooldown, g.streak
	if !g.last.at.IsZero() {
		d.ExpiresAt = g.last.at.Add(m.ttl)
	}
	switch {
	case m.ttl <= 0 || now.Before(m.updated):
		d.Status, d.Reason, d.BlockNew = "unknown", "invalid_clock_or_state", true
	case g.last.at.IsZero():
		d.Status, d.Reason = "unknown", "no_measurements"
	case !now.Before(d.ExpiresAt):
		d.Status, d.Reason, d.Streak = "stale", "expired", 0
	case d.Streak > 0 && d.Streak < len(g.votes) && (d.Status == "unavailable") != g.blocked:
		d.Reason = "awaiting_consecutive_rounds"
	case d.Streak == len(g.votes) && now.Before(g.cooldown) && (d.Status == "unavailable") != g.blocked:
		d.Reason = "cooldown"
	}
	if m.mode == "overload" {
		d.BlockNew, d.Reason = true, "manual_recovery_required"
	}
	if m.mode == "freeze" {
		d.Reason = "operator_freeze"
	}
	return d
}
