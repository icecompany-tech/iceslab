package nativegre

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// IdleProber schedules diagnostics for one link. A caller invokes RunDue on
// its own timer. Calls are serialized and missed ticks are never replayed.
// An independent coordinator supplies current approval, lease and continuity.
type IdleProber struct {
	link   uuid.UUID
	pair   uuid.UUID
	policy IdleProbePolicy
	read   ReadIdlePath
	agent  IdleProbeAgent
	now    func() time.Time

	mu         sync.Mutex
	busy       bool
	next       time.Time
	reset      time.Time
	remaining  int
	lastClient time.Time
	stats      map[IdleProbeDirection]IdleDirectionStats
}

func NewIdleProber(link, pair uuid.UUID, policy IdleProbePolicy, read ReadIdlePath, agent IdleProbeAgent, now func() time.Time) (*IdleProber, error) {
	if link == uuid.Nil || pair == uuid.Nil || !policy.valid() || read == nil || agent == nil || now == nil {
		return nil, ErrIdleProbePolicy
	}
	start := now()
	if start.IsZero() {
		return nil, ErrIdleProbePolicy
	}
	policy.Directions = slices.Clone(policy.Directions)
	return &IdleProber{
		link: link, pair: pair, policy: policy, read: read, agent: agent, now: now,
		next: start.Add(policy.Interval), remaining: policy.MaxBytesPerSlot,
		reset: start.Add(policy.Interval), stats: make(map[IdleProbeDirection]IdleDirectionStats, 2),
	}, nil
}

// Stats reports the most recent probe evidence and its timestamps.
func (p *IdleProber) Stats(direction IdleProbeDirection) IdleDirectionStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats[direction]
}

func (p *IdleProber) enter() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy {
		return false
	}
	p.busy = true
	return true
}

func (p *IdleProber) leave() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy = false
}

// RunDue attempts the configured peer checks once when due. Skipped or failed
// intervals cannot accumulate into a burst when the path becomes available.
func (p *IdleProber) RunDue(ctx context.Context) error {
	if !p.enter() {
		return ErrIdleProbeBusy
	}
	defer p.leave()
	now := p.now()
	if now.Before(p.next) {
		return nil
	}
	p.next = now.Add(p.policy.Interval)
	var failures []error
	for _, direction := range p.policy.Directions {
		if _, err := p.run(ctx, IdleKeepalive, direction, netip.Prefix{}, netip.Addr{}, nil); err != nil {
			failures = append(failures, err)
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(failures...)
}

// CheckAfterIdle makes two distinct, entry-to-exit synthetic client requests
// without a warm-up probe. It reports the first failure and never retries the
// first request as though it were still the first.
func (p *IdleProber) CheckAfterIdle(ctx context.Context, source netip.Prefix) (IdleCheckResult, error) {
	if !source.IsValid() || !source.Addr().Is4() || source != source.Masked() {
		return IdleCheckResult{}, ErrIdleProbePolicy
	}
	if !p.enter() {
		return IdleCheckResult{}, ErrIdleProbeBusy
	}
	defer p.leave()

	first, err := p.run(ctx, IdleFirst, IdleEntryToExit, source, netip.Addr{}, func(path IdlePath, at time.Time) error {
		if path.ContinuousSince.IsZero() || path.ContinuousSince.After(at.Add(-NativeGREIdleWindow)) ||
			path.LastClientTraffic.After(at.Add(-NativeGREIdleWindow)) || p.lastClient.After(at.Add(-NativeGREIdleWindow)) {
			return ErrIdleProbeIncomplete
		}
		p.refreshBudget(at)
		if p.remaining < 2*p.policy.MaxBytesPerProbe {
			return ErrIdleProbeBudget
		}
		return nil
	})
	result := IdleCheckResult{First: first}
	if err != nil {
		return result, err
	}

	repeat, err := p.run(ctx, IdleRepeat, IdleEntryToExit, source, first.ObservedSNAT, func(path IdlePath, at time.Time) error {
		if path.ContinuousSince.IsZero() || path.ContinuousSince.After(p.lastClient) || path.ContinuousSince.After(at) {
			return ErrIdleProbeIncomplete
		}
		return nil
	})
	result.Repeat = repeat
	return result, err
}

func (p *IdleProber) refreshBudget(now time.Time) {
	if !now.Before(p.reset) {
		p.remaining = p.policy.MaxBytesPerSlot
		p.reset = now.Add(p.policy.Interval)
	}
}

func (p *IdleProber) current(ctx context.Context) (IdlePath, error) {
	path, err := p.read(ctx, p.link)
	if err != nil {
		return IdlePath{}, errors.Join(ErrIdleProbePermit, err)
	}
	r, a, now := path.Record, path.Admission, p.now()
	if r.Status != Active || r.Plan.LinkID != p.link || r.Plan.PairID != p.pair ||
		path.ContinuousSince.After(now) || path.LastClientTraffic.After(now) {
		return IdlePath{}, ErrIdleProbePermit
	}
	digest, err := r.Plan.Digest()
	if err != nil || digest != r.PlanSHA256 {
		return IdlePath{}, ErrIdleProbePermit
	}
	if err := r.Plan.Ready(a.Pair, a.Resources, a.Entry, a.Exit, r.EntryProbe, r.ExitProbe, now); err != nil {
		return IdlePath{}, fmt.Errorf("%w: %w", ErrIdleProbePermit, err)
	}
	return path, nil
}

func (p *IdleProber) run(ctx context.Context, kind IdleProbeKind, dir IdleProbeDirection, source netip.Prefix, sameSNAT netip.Addr, check func(IdlePath, time.Time) error) (IdleProbeReport, error) {
	if err := ctx.Err(); err != nil {
		return IdleProbeReport{}, fmt.Errorf("idle probe context: %w", err)
	}
	probeCtx, cancel := context.WithTimeout(ctx, p.policy.Timeout)
	defer cancel()
	path, err := p.current(probeCtx)
	if err != nil {
		p.note(dir, IdleFailurePermit, IdleProbeReport{}, false)
		return IdleProbeReport{}, err
	}
	now := p.now()
	if check != nil {
		if err := check(path, now); err != nil {
			if errors.Is(err, ErrIdleProbeBudget) {
				p.note(dir, IdleFailureBudget, IdleProbeReport{}, false)
			}
			return IdleProbeReport{}, err
		}
	}
	expectedSNAT := netip.Addr{}
	if kind != IdleKeepalive {
		for _, policy := range path.Record.Plan.Policies {
			if policy.Source == source {
				expectedSNAT = policy.SNAT
				break
			}
		}
		if !expectedSNAT.IsValid() || (sameSNAT.IsValid() && sameSNAT != expectedSNAT) {
			p.note(dir, IdleFailurePermit, IdleProbeReport{}, false)
			return IdleProbeReport{}, ErrIdleProbePermit
		}
	}
	p.refreshBudget(now)
	if p.remaining < p.policy.MaxBytesPerProbe {
		p.note(dir, IdleFailureBudget, IdleProbeReport{}, false)
		return IdleProbeReport{}, ErrIdleProbeBudget
	}

	request, err := makeIdleProbe(path.Record, kind, dir, source, now, p.policy)
	if err != nil {
		return IdleProbeReport{}, err
	}
	budget := request.Deadline.Sub(p.now())
	if budget <= 0 {
		p.note(dir, IdleFailurePermit, IdleProbeReport{}, false)
		return IdleProbeReport{}, ErrIdleProbePermit
	}
	p.remaining -= request.MaxBytes
	// Both failed and successful dispatched first requests end the local idle
	// observation. An ambiguous response might still have warmed the path.
	if kind == IdleFirst || kind == IdleRepeat {
		p.lastClient = now
	}
	p.noteAttempt(dir)
	sendCtx, stop := context.WithTimeout(probeCtx, budget)
	report, err := p.agent.ProbeIdle(sendCtx, request)
	sendErr := sendCtx.Err()
	stop()
	if err != nil || sendErr != nil {
		p.note(dir, IdleFailureTransport, IdleProbeReport{}, false)
		return IdleProbeReport{}, errors.Join(ErrIdleProbePath, err, sendErr)
	}
	if !p.now().Before(request.Deadline) {
		p.note(dir, IdleFailurePermit, IdleProbeReport{}, false)
		return IdleProbeReport{}, ErrIdleProbePermit
	}
	if !validIdleProbeReport(request, report, p.policy.Timeout) {
		p.note(dir, IdleFailureEvidence, IdleProbeReport{}, false)
		return IdleProbeReport{}, ErrIdleProbeEvidence
	}

	// A valid receipt provides the actual bounded cost even when it reports
	// loss. Ambiguous or malformed outcomes consume the entire reservation.
	p.remaining += request.MaxBytes - report.Bytes
	if !report.Protocol47 || report.Received == 0 ||
		(kind != IdleKeepalive && (!report.HTTPS || !report.UDPEcho || report.ObservedSNAT != expectedSNAT)) {
		p.note(dir, IdleFailurePath, report, true)
		return report, ErrIdleProbePath
	}
	latest, err := p.current(probeCtx)
	if err != nil || probeCtx.Err() != nil || !p.now().Before(request.Deadline) || latest.Record.PlanSHA256 != path.Record.PlanSHA256 ||
		(kind == IdleFirst && (!latest.ContinuousSince.Equal(path.ContinuousSince) || latest.LastClientTraffic.After(now))) {

		p.note(dir, IdleFailurePermit, report, true)
		return IdleProbeReport{}, errors.Join(ErrIdleProbePermit, err, probeCtx.Err())
	}
	p.note(dir, "", report, true)
	return report, nil
}

func makeIdleProbe(r Record, kind IdleProbeKind, dir IdleProbeDirection, source netip.Prefix, now time.Time, policy IdleProbePolicy) (IdleProbeRequest, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return IdleProbeRequest{}, fmt.Errorf("identify idle probe: %w", err)
	}
	local, peer := r.fence(Entry), r.fence(Exit)
	if dir == IdleExitToEntry {
		local, peer = peer, local
	}
	deadline := now.Add(policy.Timeout)
	if r.Plan.ValidUntil.Before(deadline) {
		deadline = r.Plan.ValidUntil
	}
	return IdleProbeRequest{
		ID: id, Kind: kind, Direction: dir, Local: local, Peer: peer, Source: source,
		Deadline: deadline, MaxBytes: policy.MaxBytesPerProbe,
	}, nil
}

func validIdleProbeReport(q IdleProbeRequest, r IdleProbeReport, timeout time.Duration) bool {
	if r.ID != q.ID || r.Kind != q.Kind || r.Direction != q.Direction ||
		checkReceipt(q.Local, r.Local, nil) != nil || checkReceipt(q.Peer, r.Peer, nil) != nil ||
		r.Bytes < 0 || r.Bytes > q.MaxBytes || r.Sent < 0 || r.Sent > r.Bytes ||
		r.Received < 0 || r.Received > r.Sent || r.Latency < 0 || r.Latency > timeout {
		return false
	}
	if q.Kind == IdleKeepalive {
		return !r.HTTPS && !r.UDPEcho && !r.ObservedSNAT.IsValid()
	}
	return r.Sent > 0
}

func (p *IdleProber) noteAttempt(dir IdleProbeDirection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.stats[dir]
	s.Attempts++
	p.stats[dir] = s
}

func (p *IdleProber) note(dir IdleProbeDirection, reason IdleProbeFailure, report IdleProbeReport, measured bool) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.stats[dir]
	if measured {
		s.Sent += uint64(report.Sent)
		s.Received += uint64(report.Received)
		s.Bytes += uint64(report.Bytes)
		s.LastLatency = report.Latency
	}
	if reason == "" {
		if !s.Healthy && !s.LastFailure.IsZero() {
			s.Recoveries++
			s.LastRecovery = now
		}
		s.LastSuccess, s.Healthy = now, true
	} else {
		if reason == IdleFailureBudget {
			s.Skipped++
		} else {
			s.Failures++
			s.LastFailure, s.LastFailureReason, s.Healthy = now, reason, false
		}
	}
	p.stats[dir] = s
}
