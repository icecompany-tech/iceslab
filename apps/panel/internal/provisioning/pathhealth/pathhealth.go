// Package pathhealth evaluates observations for one exact network-scoped path.
// Its decisions only restrict eligibility for new assignments.
package pathhealth

import (
	"errors"
	"net/netip"
	"time"
)

const (
	threshold   = 3
	cooldown    = 10 * time.Minute
	historySize = 32
)

var (
	ErrInvalid      = errors.New("invalid path health input")
	ErrSequence     = errors.New("path health observation is duplicate or out of order")
	ErrManualReturn = errors.New("entry return requires fresh ingress and normal load evidence")
)

// Path identifies the exact route and test version. Network is the scope of
// the eligibility decision, independent of each observer's failure domain.
type Path struct {
	Network, Entry, Transport, Exit, Service, Version string
	IP                                                netip.Addr
}

type Stage uint8

const (
	Agent Stage = iota
	DNS
	TCP
	TLS
	Entry
	Tunnel
	ExitIP
	ClientFirst
	ClientRepeat
	HTTPS
	UDP
	Object
	Service
	GoogleRegion
	Gemini
	YouTubeStart
	YouTubeSeek
	YouTubeRate
	YouTubeAds
	EntryLoad
	stageCount
)

type Verdict string

const (
	Unknown     Verdict = "unknown"
	Healthy     Verdict = "healthy"
	Degraded    Verdict = "degraded"
	Unavailable Verdict = "unavailable"
	Stale       Verdict = "stale"
)

// Point is a preapproved operator observer. Network identifies its independent
// failure domain. ControlID identifies its approved control test.
type Point struct {
	ID, Network, ControlID string
}

type Policy struct {
	// MetricsWindow bounds one diagnostic window; zero uses five minutes.
	MetricsWindow time.Duration
	MaxAge        time.Duration
	Points        []Point
	// MinRatePercent enables a diagnostic degradation threshold against the
	// historical rate for the same path and stage. Zero disables it.
	MinRatePercent int
}

type Control struct {
	ID         string
	ObservedAt time.Time
	Result     Verdict
	RateBPS    int64
}

type Baseline struct {
	Path       Path
	Stage      Stage
	ObservedAt time.Time
	RateBPS    int64
}

// Observation identity and Control are provided by the trusted collector.
// RunID must increase for a point and stage. A control timestamp cannot be
// reused to vote in another round.
type Observation struct {
	PointID    string
	RunID      uint64
	Path       Path
	Stage      Stage
	ObservedAt time.Time
	Result     Verdict
	Control    Control
	RateBPS    int64
	Baseline   *Baseline
}

type Round struct {
	Stage        Stage
	Sequence     uint64
	ObservedAt   time.Time
	Observations []Observation
}

type Reason string

const (
	NoEvidence         Reason = "no_evidence"
	Insufficient       Reason = "insufficient_independent_evidence"
	Disagreement       Reason = "observers_disagree"
	ControlUnavailable Reason = "control_unavailable"
	EvidenceExpired    Reason = "evidence_expired"
	PathUnavailable    Reason = "path_unavailable"
	PathDegraded       Reason = "path_degraded"
	EntryOverloaded    Reason = "entry_overloaded"
)

type Evidence struct {
	PointID, Network string
	RunID            uint64
	ObservedAt       time.Time
	ControlAt        time.Time
	Result           Verdict
	RateBPS          int64
}

type RoundResult struct {
	Sequence               uint64
	ObservedAt, ValidUntil time.Time
	Verdict                Verdict
	Reason                 Reason
	IndependentNetworks    int
	Evidence               []Evidence
}

type StageView struct {
	Stage               Stage
	Verdict             Verdict
	Reason              Reason
	ValidUntil          time.Time
	IndependentNetworks int
	Failures, Successes int
	Restricted          bool
	ChangedAt           time.Time
	LastFailure         Reason
	LastFailureAt       time.Time
	History             []RoundResult
}

type ManualDecision struct {
	Actor, Reason string
	At            time.Time
}

// Decision is an eligibility veto for this path. Existing sessions do not
// consume this decision. An absent veto does not establish authorization.
type Decision struct {
	Path                Path
	Stages              []StageView
	BlockNewAssignments bool
	EntryDraining       bool
	ManualHold          bool
	LastManual          ManualDecision
}
