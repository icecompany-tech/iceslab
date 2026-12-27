package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"
)

const NativeGREIdleWindow = 10 * time.Minute

type IdleProbeDirection string

const (
	IdleExitToEntry IdleProbeDirection = "exit_to_entry"
	IdleEntryToExit IdleProbeDirection = "entry_to_exit"
)

type IdleProbeKind string

const (
	IdleKeepalive IdleProbeKind = "keepalive"
	IdleFirst     IdleProbeKind = "first_request"
	IdleRepeat    IdleProbeKind = "repeat_request"
)

var (
	ErrIdleProbePolicy     = errors.New("invalid native GRE idle probe policy")
	ErrIdleProbeBusy       = errors.New("native GRE idle probe is already running")
	ErrIdleProbePermit     = errors.New("native GRE idle probe requires a current approved permit")
	ErrIdleProbeBudget     = errors.New("native GRE idle probe budget exhausted")
	ErrIdleProbeIncomplete = errors.New("ten minutes of continuous idle path not established")
	ErrIdleProbePath       = errors.New("native GRE probe path unavailable")
	ErrIdleProbeEvidence   = errors.New("invalid native GRE idle probe receipt")
)

type IdleProbePolicy struct {
	Directions       []IdleProbeDirection
	Interval         time.Duration
	Timeout          time.Duration
	MaxBytesPerProbe int
	MaxBytesPerSlot  int
}

func DefaultIdleProbePolicy() IdleProbePolicy {
	return IdleProbePolicy{
		Directions: []IdleProbeDirection{IdleExitToEntry}, Interval: time.Minute,
		Timeout: 3 * time.Second, MaxBytesPerProbe: 4096, MaxBytesPerSlot: 16384,
	}
}

func (p IdleProbePolicy) valid() bool {
	if len(p.Directions) == 0 || len(p.Directions) > 2 ||
		p.Interval < 5*time.Second || p.Interval > 10*time.Minute ||
		p.Timeout <= 0 || p.Timeout > 5*time.Second || p.Timeout > p.Interval ||
		p.MaxBytesPerProbe < 64 || p.MaxBytesPerProbe > 16*1024 ||
		p.MaxBytesPerSlot < p.MaxBytesPerProbe*len(p.Directions) || p.MaxBytesPerSlot > 64*1024 {
		return false
	}
	if len(p.Directions) == 1 {
		return p.Directions[0] == IdleExitToEntry || p.Directions[0] == IdleEntryToExit
	}
	return slices.Contains(p.Directions, IdleExitToEntry) && slices.Contains(p.Directions, IdleEntryToExit)
}

// IdlePath is trusted control-plane data. ContinuousSince must attest to a
// gap-free, unchanged packet path across permits. LastClientTraffic excludes
// all keepalives and synthetic probes. A zero ContinuousSince is unknown.
type IdlePath struct {
	Record            Record
	Admission         Admission
	ContinuousSince   time.Time
	LastClientTraffic time.Time
}

type ReadIdlePath func(context.Context, uuid.UUID) (IdlePath, error)

// IdleProbeRequest contains no selectable target. The agent can only use the
// approved peer and the selected policy. It must check the two fences and
// deadline, honor cancellation and count all transmitted and received probe
// bytes against MaxBytes. First and repeat are separate synthetic client
// requests through the native path and a fixed, operator-approved observer.
type IdleProbeRequest struct {
	ID          uuid.UUID
	Kind        IdleProbeKind
	Direction   IdleProbeDirection
	Local, Peer Fence
	Source      netip.Prefix
	Deadline    time.Time
	MaxBytes    int
}

type IdleProbeReport struct {
	ID           uuid.UUID
	Kind         IdleProbeKind
	Direction    IdleProbeDirection
	Local, Peer  Fence
	Bytes        int
	Sent         int
	Received     int
	Latency      time.Duration
	Protocol47   bool
	HTTPS        bool
	UDPEcho      bool
	ObservedSNAT netip.Addr
}

type IdleProbeAgent interface {
	ProbeIdle(context.Context, IdleProbeRequest) (IdleProbeReport, error)
}

type IdleProbeFailure string

const (
	IdleFailurePermit    IdleProbeFailure = "permit_unavailable"
	IdleFailureBudget    IdleProbeFailure = "budget_exhausted"
	IdleFailureTransport IdleProbeFailure = "transport"
	IdleFailureEvidence  IdleProbeFailure = "invalid_evidence"
	IdleFailurePath      IdleProbeFailure = "path_unavailable"
)

// IdleDirectionStats records probe evidence only. A healthy result does not
// grant routing or assignment rights. Packet totals include valid loss reports.
type IdleDirectionStats struct {
	Attempts, Failures, Skipped, Recoveries uint64
	Sent, Received, Bytes                   uint64
	LastLatency                             time.Duration
	LastSuccess, LastFailure                time.Time
	LastRecovery                            time.Time
	LastFailureReason                       IdleProbeFailure
	Healthy                                 bool
}

type IdleCheckResult struct {
	First, Repeat IdleProbeReport
}
