package pathhealth

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type pointCursor struct {
	run                 uint64
	observedAt, control time.Time
}

type stageState struct {
	view       StageView
	sequence   uint64
	observedAt time.Time
	cursors    map[string]pointCursor
	metrics    map[string]metricWindow
}

// Engine is owned by one caller. It has no external clock or I/O.
type Engine struct {
	path       Path
	policy     Policy
	points     map[string]Point
	stages     [stageCount]stageState
	entry      *EntryGroup
	hold       bool
	lastManual ManualDecision
}

func New(path Path, policy Policy) (*Engine, error) {
	if policy.MetricsWindow == 0 {
		policy.MetricsWindow = DefaultMetricsWindow
	}
	if !validPath(path) || policy.MaxAge <= 0 || policy.MaxAge > 24*time.Hour || policy.MetricsWindow < time.Second || policy.MetricsWindow > MaxMetricsWindow ||
		len(policy.Points) < 2 || len(policy.Points) > 64 ||
		policy.MinRatePercent < 0 || policy.MinRatePercent > 100 {
		return nil, ErrInvalid
	}
	e := &Engine{path: path, policy: Policy{MaxAge: policy.MaxAge, MinRatePercent: policy.MinRatePercent, MetricsWindow: policy.MetricsWindow}, points: make(map[string]Point, len(policy.Points))}
	e.entry = &EntryGroup{entry: path.Entry}
	networks := make(map[string]bool)
	for _, p := range policy.Points {
		if !validLabel(p.ID) || !validLabel(p.Network) || !validLabel(p.ControlID) || e.points[p.ID].ID != "" {
			return nil, ErrInvalid
		}
		e.points[p.ID] = p
		networks[p.Network] = true
	}
	if len(networks) < 2 {
		return nil, ErrInvalid
	}
	for stage := range stageCount {
		e.stages[stage].view = StageView{Stage: stage, Verdict: Unknown, Reason: NoEvidence}
		e.stages[stage].cursors = make(map[string]pointCursor)
	}
	return e, nil
}

func validPath(p Path) bool {
	return validLabel(p.Network) && validLabel(p.Entry) && validLabel(p.Transport) &&
		validLabel(p.Exit) && validLabel(p.Service) && validLabel(p.Version) && p.IP.IsValid() && p.IP.Zone() == "" &&
		!p.IP.Is4In6() && p.IP.IsGlobalUnicast()
}

func validLabel(s string) bool { return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s }

func (e *Engine) Apply(round Round, now time.Time) error {
	if round.Stage >= stageCount || round.Sequence == 0 || round.ObservedAt.IsZero() ||
		now.IsZero() || now.Before(round.ObservedAt) || now.Before(e.entry.lastUpdate) || len(round.Observations) > len(e.points) {
		return ErrInvalid
	}
	s := &e.stages[round.Stage]
	if round.Sequence <= s.sequence || !round.ObservedAt.After(s.observedAt) {
		return ErrSequence
	}
	result, cursors, err := e.evaluate(round, now, s)
	if err != nil {
		return err
	}
	if !now.Before(s.view.ValidUntil) {
		s.view.Failures, s.view.Successes = 0, 0
	}
	for id, cursor := range cursors {
		s.cursors[id] = cursor
	}
	s.sequence, s.observedAt, e.entry.lastUpdate = round.Sequence, round.ObservedAt, now
	v := &s.view
	v.Verdict, v.Reason, v.ValidUntil, v.IndependentNetworks = result.Verdict, result.Reason, result.ValidUntil, result.IndependentNetworks
	if result.Verdict == Unavailable || result.Verdict == Degraded {
		v.LastFailure, v.LastFailureAt = result.Reason, result.ObservedAt
	}
	if len(v.History) == historySize {
		copy(v.History, v.History[1:])
		v.History = v.History[:len(v.History)-1]
	}
	v.History = append(v.History, result)
	e.transition(v, now)
	return nil
}

func (e *Engine) transition(v *StageView, now time.Time) {
	failed := v.Verdict == Unavailable || v.Stage == EntryLoad && v.Verdict == Degraded
	switch {
	case failed:
		v.Failures, v.Successes = min(v.Failures+1, threshold), 0
	case v.Verdict == Healthy:
		v.Successes, v.Failures = min(v.Successes+1, threshold), 0
	default:
		v.Failures, v.Successes = 0, 0
	}
	if v.Stage == EntryLoad {
		// Every independently confirmed overload restarts the shared pause.
		if failed {
			e.entry.overload(now)
		}
		return
	}
	if !gatesPath(v.Stage) || !v.ChangedAt.IsZero() && now.Before(v.ChangedAt.Add(cooldown)) {
		return
	}
	if !v.Restricted && v.Failures == threshold {
		v.Restricted, v.ChangedAt = true, now
		v.Failures = 0
	} else if v.Restricted && v.Successes == threshold {
		v.Restricted, v.ChangedAt = false, now
		v.Successes = 0
	}
}

// Only the actual path stages can veto new assignments. Independent agent,
// transport and service-specific observations remain visible as diagnostics;
// for example, HTTPS reaching an entry does not confirm a client connection.
func gatesPath(stage Stage) bool {
	return stage == Entry || stage == Tunnel || stage == ExitIP || stage == ClientFirst || stage == Service
}

func (e *Engine) Snapshot(now time.Time) Decision {
	if now.Before(e.entry.lastUpdate) {
		now = e.entry.lastUpdate
	}
	out := Decision{
		Path: e.path, Stages: make([]StageView, 0, stageCount), EntryDraining: e.entry.draining,
		ManualHold: e.hold, LastManual: e.lastManual, BlockNewAssignments: e.hold || e.entry.draining,
	}
	if !e.entry.lastManual.At.IsZero() && !e.entry.lastManual.At.Before(out.LastManual.At) {
		out.LastManual = e.entry.lastManual
	}
	for _, state := range e.stages {
		view := state.view
		if view.Stage == EntryLoad {
			view.Restricted = e.entry.draining
			view.ChangedAt = e.entry.overloadedAt
			if !e.entry.draining && !e.entry.lastManual.At.IsZero() {
				view.ChangedAt = e.entry.lastManual.At
			}
		}
		if !view.ValidUntil.IsZero() && !now.Before(view.ValidUntil) {
			view.Verdict, view.Reason = Stale, EvidenceExpired
			view.IndependentNetworks, view.Failures, view.Successes = 0, 0, 0
		}
		view.History = slices.Clone(view.History)
		for i := range view.History {
			view.History[i].Evidence = slices.Clone(view.History[i].Evidence)
		}
		out.BlockNewAssignments = out.BlockNewAssignments || view.Restricted
		out.Stages = append(out.Stages, view)
	}
	return out
}

// SetManualHold pins or clears an operator veto for this exact path. Clearing
// a manual hold leaves existing automatic restrictions in force.
func (e *Engine) SetManualHold(hold bool, action ManualDecision, now time.Time) error {
	if err := e.validateAction(action, now); err != nil {
		return err
	}
	e.hold, e.lastManual, e.entry.lastUpdate = hold, action, now
	return nil
}

// ReturnEntry ends a latched overload only following explicit operator action,
// the switching pause, and fresh positive ingress and entry-load observations
// taken after the overload was confirmed.
func (e *Engine) ReturnEntry(action ManualDecision, now time.Time) error {
	if err := e.validateAction(action, now); err != nil {
		return err
	}
	if !e.entry.draining || now.Before(e.entry.overloadedAt.Add(cooldown)) || e.stages[Entry].view.Restricted ||
		!e.freshReturnEvidence(Entry, now) || !e.freshReturnEvidence(EntryLoad, now) {
		return ErrManualReturn
	}
	e.entry.draining, e.entry.lastManual, e.lastManual, e.entry.lastUpdate = false, action, action, now
	load := &e.stages[EntryLoad].view
	load.Restricted, load.ChangedAt = false, now
	load.Successes, load.Failures = 0, 0
	return nil
}

func (e *Engine) freshReturnEvidence(stage Stage, now time.Time) bool {
	s := e.stages[stage]
	if s.view.Verdict != Healthy || !now.Before(s.view.ValidUntil) || !s.observedAt.After(e.entry.overloadedAt) {
		return false
	}
	last := s.view.History[len(s.view.History)-1]
	for _, item := range last.Evidence {
		if !item.ObservedAt.After(e.entry.overloadedAt) || !item.ControlAt.After(e.entry.overloadedAt) {
			return false
		}
	}
	return true
}

func (e *Engine) validateAction(action ManualDecision, now time.Time) error {
	if !validLabel(action.Actor) || strings.TrimSpace(action.Reason) == "" || len(action.Reason) > 500 ||
		now.IsZero() || now.Before(e.entry.lastUpdate) || !action.At.Equal(now) {
		return fmt.Errorf("operator path health decision: %w", ErrInvalid)
	}
	return nil
}
