package pathhealth

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"time"
)

type vote struct {
	evidence   Evidence
	validUntil time.Time
}

func (e *Engine) evaluate(round Round, now time.Time, state *stageState) (RoundResult, map[string]pointCursor, error) {
	result := RoundResult{
		Sequence: round.Sequence, ObservedAt: round.ObservedAt,
		ValidUntil: round.ObservedAt.Add(e.policy.MaxAge), Verdict: Unknown, Reason: Insufficient,
	}
	cursors := make(map[string]pointCursor, len(round.Observations))
	controlsMissing := false
	var votes []vote
	for _, o := range round.Observations {
		p, found := e.points[o.PointID]
		if !found || o.Path != e.path || o.Stage != round.Stage {
			return RoundResult{}, nil, fmt.Errorf("observation scope: %w", ErrInvalid)
		}
		cursor, err := observationCursor(o, p, round, state)
		if err != nil {
			return RoundResult{}, nil, err
		}
		if _, duplicate := cursors[p.ID]; duplicate {
			return RoundResult{}, nil, ErrSequence
		}
		cursors[p.ID] = cursor
		expires := o.ObservedAt.Add(e.policy.MaxAge)
		if !now.Before(expires) || o.Result == Unknown {
			continue
		}
		controlExpires := o.Control.ObservedAt.Add(e.policy.MaxAge)
		if o.Control.Result != Healthy || !now.Before(controlExpires) {
			controlsMissing = true
			continue
		}
		fact := Evidence{
			PointID: p.ID, Network: p.Network, RunID: o.RunID, ObservedAt: o.ObservedAt,
			ControlAt: o.Control.ObservedAt, Result: o.Result, RateBPS: o.RateBPS,
		}
		if e.rateDegraded(o, now) {
			fact.Result = Degraded
		}
		votes = append(votes, vote{evidence: fact, validUntil: earlier(expires, controlExpires)})
	}

	if !now.Before(result.ValidUntil) {
		result.Verdict, result.Reason = Stale, EvidenceExpired
		return result, cursors, nil
	}
	since := state.view.ChangedAt
	if round.Stage == EntryLoad && e.entry.lastManual.At.After(since) {
		// Filter on each sample and its control, including on sibling paths
		// that have never received their own manual return.
		since = e.entry.lastManual.At
	}
	result = summarize(result, votes, round.Stage, controlsMissing, since)
	return result, cursors, nil
}

func observationCursor(o Observation, p Point, round Round, state *stageState) (pointCursor, error) {
	if o.RunID == 0 || o.ObservedAt.IsZero() || o.ObservedAt.After(round.ObservedAt) ||
		o.RateBPS < 0 || !validResult(o.Result) {
		return pointCursor{}, ErrInvalid
	}
	prev := state.cursors[p.ID]
	if o.RunID <= prev.run || !o.ObservedAt.After(prev.observedAt) {
		return pointCursor{}, ErrSequence
	}
	cursor := pointCursor{run: o.RunID, observedAt: o.ObservedAt, control: prev.control}
	if o.Control == (Control{}) {
		return cursor, nil
	}
	c := o.Control
	if c.ID != p.ControlID || c.ObservedAt.IsZero() || c.ObservedAt.After(round.ObservedAt) || c.RateBPS < 0 || !validResult(c.Result) {
		return pointCursor{}, ErrInvalid
	}
	if !c.ObservedAt.After(prev.control) {
		return pointCursor{}, ErrSequence
	}
	cursor.control = c.ObservedAt
	return cursor, nil
}

func validResult(v Verdict) bool {
	switch v {
	case Healthy, Degraded, Unavailable, Unknown:
		return true
	case Stale:
		return false
	default:
		return false
	}
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func summarize(result RoundResult, votes []vote, stage Stage, controlsMissing bool, since time.Time) RoundResult {
	slices.SortFunc(votes, func(a, b vote) int { return cmp.Compare(a.evidence.PointID, b.evidence.PointID) })
	networks := make(map[string]bool)
	var consensus Verdict
	mixed := false
	for _, v := range votes {
		if !v.evidence.ObservedAt.After(since) || !v.evidence.ControlAt.After(since) {
			continue
		}
		result.Evidence = append(result.Evidence, v.evidence)
		result.ValidUntil = earlier(result.ValidUntil, v.validUntil)
		networks[v.evidence.Network] = true
		if consensus == "" {
			consensus = v.evidence.Result
		} else if consensus != v.evidence.Result {
			mixed = true
		}
	}
	result.IndependentNetworks = len(networks)
	switch {
	case mixed:
		result.Reason = Disagreement
	case result.IndependentNetworks < 2:
		if controlsMissing {
			result.Reason = ControlUnavailable
		}
	default:
		result.Verdict, result.Reason = consensus, ""
		switch consensus {
		case Unavailable:
			result.Reason = PathUnavailable
		case Degraded:
			result.Reason = PathDegraded
			if stage == EntryLoad {
				result.Reason = EntryOverloaded
			}
		case Healthy:
		case Unknown, Stale:
			result.Reason = Insufficient
		}
	}
	return result
}

func (e *Engine) rateDegraded(o Observation, now time.Time) bool {
	b := o.Baseline
	if e.policy.MinRatePercent == 0 || o.Result != Healthy || o.RateBPS == 0 || o.Control.RateBPS == 0 || b == nil ||
		b.Path != o.Path || b.Stage != o.Stage || b.ObservedAt.IsZero() || !b.ObservedAt.Before(o.ObservedAt) ||
		!now.Before(b.ObservedAt.Add(e.policy.MaxAge)) || b.RateBPS <= 0 {
		return false
	}
	return rateBelow(o.RateBPS, b.RateBPS, e.policy.MinRatePercent) &&
		rateBelow(o.RateBPS, o.Control.RateBPS, e.policy.MinRatePercent)
}

func rateBelow(rate, baseline int64, percent int) bool {
	hi, lo := bits.Mul64(uint64(rate), 100)
	limitHi, limitLo := bits.Mul64(uint64(baseline), uint64(percent))
	return hi < limitHi || hi == limitHi && lo < limitLo
}
