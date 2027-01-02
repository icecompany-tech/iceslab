package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
)

const profileConnectWorkers = 8

const profileConnectProbeTimeout = 5 * time.Second

// ProfileConnectProjectionReader supplies only the public targets selected
// from PostgreSQL. It deliberately does not expose profile credentials/config.
type ProfileConnectProjectionReader interface {
	Projection(context.Context, uuid.UUID) (ProfileConnectProjection, error)
}

// ProfileConnectProbe executes one already-selected public target. A real
// network implementation can be supplied at the application boundary; tests
// use a fake and therefore cannot accidentally open sockets.
type ProfileConnectProbe interface {
	Probe(context.Context, ProfileConnectTarget) (ProfileConnectResult, error)
}

// ErrProfileConnectProbe is the safe class for a selected endpoint whose
// network/TLS probe failed. Transport details stay out of logs/HTTP.
var ErrProfileConnectProbe = errors.New("profile connect probe failed")

// ErrProfileConnectEndpointNotApproved means the target was not present in the
// stand-owned peer allowlist. It is deliberately distinct from a failed probe.
var ErrProfileConnectEndpointNotApproved = errors.New("profile connect endpoint not approved")

type profileConnectService struct {
	projection ProfileConnectProjectionReader
	probe      ProfileConnectProbe
}

func newProfileConnectService(projection ProfileConnectProjectionReader, probe ProfileConnectProbe) *profileConnectService {
	return &profileConnectService{projection: projection, probe: probe}
}

// TestConnect probes every selected target, preserving projection order even
// though at most eight probes run concurrently. A failed probe becomes a safe
// failed point while neighboring probes continue; caller cancellation is
// preserved as context.Canceled/context.DeadlineExceeded.
func (s *profileConnectService) TestConnect(ctx context.Context, profileID uuid.UUID) ([]ProfileConnectResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start profile probes: %w", err)
	}
	if s == nil || s.projection == nil || s.probe == nil {
		return nil, ErrProfileConnectProbe
	}
	projection, err := s.projection.Projection(ctx, profileID)
	if err != nil {
		return nil, fmt.Errorf("load profile projection: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("prepare profile probes: %w", err)
	}
	targets := profileConnectTargets(projection)
	if len(targets) == 0 {
		return []ProfileConnectResult{}, nil
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]ProfileConnectResult, len(targets))
	jobs := make(chan int)
	var wg sync.WaitGroup
	workers := min(profileConnectWorkers, len(targets))
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}
				probeCtx, probeCancel := context.WithTimeout(workCtx, profileConnectProbeTimeout)
				result, probeErr := s.probe.Probe(probeCtx, targets[index])
				probeCancel()
				if probeErr != nil {
					if ctx.Err() != nil {
						return
					}
					failure := "probe failed"
					if errors.Is(probeErr, ErrProfileConnectEndpointNotApproved) {
						failure = "endpoint not approved"
					}
					results[index] = profileConnectScopeNote(profileConnectFailure(targets[index], failure))
					continue
				}
				results[index] = profileConnectScopeNote(profileConnectResultWithTarget(result, targets[index]))
			}
		}()
	}
dispatch:
	for index := range targets {
		if workCtx.Err() != nil {
			break
		}
		select {
		case jobs <- index:
		case <-workCtx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("complete profile probes: %w", ctx.Err())
	}
	return results, nil
}

func profileConnectTargets(projection ProfileConnectProjection) []ProfileConnectTarget {
	targets := make([]ProfileConnectTarget, 0, len(projection.Targets)+1)
	if dest, ok := ProjectProfileConnectDest(projection); ok {
		sni := dest.SNI
		targets = append(targets, ProfileConnectTarget{
			BindingIDText: dest.BindingID, HostRemark: dest.HostRemark, Protocol: dest.Protocol,
			NodeName: dest.NodeName, Endpoint: dest.Endpoint, Port: dest.Port, Probe: dest.Probe,
			SNI: &sni, Kind: dest.Kind,
		})
	}
	for _, target := range projection.Targets {
		if target.Kind == "" {
			target.Kind = "endpoint"
		}
		targets = append(targets, target)
	}
	return targets
}

func profileConnectResultWithTarget(result ProfileConnectResult, target ProfileConnectTarget) ProfileConnectResult {
	result.BindingID = profileConnectTargetID(target)
	result.HostID = nil
	if target.HostID != nil {
		id := target.HostID.String()
		result.HostID = &id
	}
	result.HostRemark = target.HostRemark
	result.Protocol = target.Protocol
	result.NodeName = target.NodeName
	result.Endpoint = target.Endpoint
	result.Port = int(target.Port)
	result.Probe = target.Probe
	if result.Probe == "" {
		result.Probe = map[bool]string{true: "tls", false: "tcp"}[isTLSProfile(target.Protocol)]
	}
	result.Kind = target.Kind
	if result.Kind == "" {
		result.Kind = "endpoint"
	}
	result.SNI = target.SNI
	return result
}

func profileConnectTargetID(target ProfileConnectTarget) string {
	if target.BindingIDText != "" {
		return target.BindingIDText
	}
	if target.BindingID != uuid.Nil {
		return target.BindingID.String()
	}
	return ""
}

func profileConnectFailure(target ProfileConnectTarget, reason string) ProfileConnectResult {
	probe := "tcp"
	if isTLSProfile(target.Protocol) {
		probe = "tls"
	}
	var hostID *string
	if target.HostID != nil {
		value := target.HostID.String()
		hostID = &value
	}
	kind := target.Kind
	if kind == "" {
		kind = "endpoint"
	}
	return ProfileConnectResult{
		BindingID: profileConnectTargetID(target), HostID: hostID, HostRemark: target.HostRemark,
		Protocol: target.Protocol, NodeName: target.NodeName, Endpoint: target.Endpoint,
		Port: int(target.Port), Probe: probe, Kind: kind, SNI: target.SNI,
		OK: false, Error: &reason,
	}
}

func profileConnectScopeNote(result ProfileConnectResult) ProfileConnectResult {
	if result.Probe != "tcp" || result.Kind != "endpoint" {
		return result
	}
	switch result.Protocol {
	case "hysteria", "amneziawg", "mieru":
		note := "This check covers TCP reachability only. UDP connectivity was not tested."
		if result.Notes != nil && *result.Notes != "" {
			note = *result.Notes + " " + note
		}
		result.Notes = &note
	}
	return result
}
