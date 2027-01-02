package ipchecks

import (
	"time"
)

// Assess validates a completed run. It never retries, resolves DNS, opens a
// socket, or trusts script output for route/source-IP claims.
func Assess(run Run) (Assessment, error) {
	if err := run.Definition.Validate(); err != nil {
		return Assessment{}, err
	}
	assessment := Assessment{
		RunID:            run.Result.RunID,
		Ref:              run.Definition.Ref(),
		Status:           StatusUnknown,
		Reason:           ReasonInvalidResponse,
		Value:            run.Result.Value,
		ObserverID:       run.Evidence.Path.ObserverID,
		RouteID:          run.Evidence.Path.RouteID,
		SourceIP:         run.Evidence.Path.SourceIP,
		ObservedPublicIP: run.Evidence.Path.ObservedPublicIP,
		ObservedAt:       run.Evidence.Path.ObservedAt,
	}
	if !run.Result.FinishedAt.IsZero() {
		assessment.ExpiresAt = run.Result.FinishedAt.Add(run.Definition.TTL)
	}
	if run.Now.IsZero() || run.Result.RunID == "" || run.Evidence.RunID != run.Result.RunID {
		assessment.Reason = ReasonMissingEvidence
		return assessment, nil
	}
	if reason := run.Definition.Match(run.Result.Ref); reason != "" {
		assessment.Reason = reason
		return assessment, nil
	}
	if reason := run.Definition.Match(run.Evidence.Ref); reason != "" {
		assessment.Reason = reason
		return assessment, nil
	}
	if reason := validRunTiming(run, run.Now); reason != "" {
		assessment.Reason = reason
		return assessment, nil
	}
	if reason := terminalUnknownReason(run.Result.Reason); reason != "" {
		assessment.Reason = reason
		return assessment, nil
	}
	if run.Result.Status == StatusUnknown {
		assessment.Reason = normalizeReason(run.Result.Reason, ReasonObserverUnavailable)
		return assessment, nil
	}
	if run.Result.Status != StatusPass && run.Result.Status != StatusFail {
		assessment.Reason = ReasonInvalidResponse
		return assessment, nil
	}
	if reason := validateObserverEvidence(run.Definition, run.Evidence, run.Now); reason != "" {
		assessment.Reason = reason
		return assessment, nil
	}

	if !run.Now.Before(assessment.ExpiresAt) {
		assessment.Status = StatusStale
		assessment.Reason = ReasonExpired
		return assessment, nil
	}
	if run.Result.Status == StatusFail {
		assessment.Status = StatusFail
		assessment.Reason = normalizeReason(run.Result.Reason, ReasonFailed)
		return assessment, nil
	}
	assessment.Status = StatusPass
	assessment.Reason = ReasonPass
	return assessment, nil
}

func terminalUnknownReason(reason ReasonCode) ReasonCode {
	switch reason {
	case ReasonCAPTCHA, ReasonTimeout, ReasonInvalidResponse, ReasonObserverUnavailable,
		ReasonPositiveControl, ReasonVersionChanged, ReasonDigestChanged, ReasonParametersChanged,
		ReasonRouteMismatch, ReasonDNSRouteMismatch, ReasonSourceIPMismatch, ReasonPublicIPMismatch,
		ReasonSpoofedEvidence, ReasonInvalidTiming, ReasonMissingEvidence:
		return reason
	case ReasonPass, ReasonFailed, ReasonExpired:
		return ""
	default:
		return ""
	}
}

func validRunTiming(run Run, now time.Time) ReasonCode {
	if run.Result.StartedAt.IsZero() || run.Result.FinishedAt.IsZero() || run.Result.FinishedAt.Before(run.Result.StartedAt) || run.Result.FinishedAt.After(now) {
		return ReasonInvalidTiming
	}
	if run.Result.FinishedAt.Sub(run.Result.StartedAt) > run.Definition.Timeout {
		return ReasonTimeout
	}
	if run.Evidence.ObservedAt.IsZero() || run.Evidence.ObservedAt.Before(run.Result.StartedAt) || run.Evidence.ObservedAt.After(now) ||
		run.Evidence.Path.ObservedAt.IsZero() || run.Evidence.Path.ObservedAt.Before(run.Result.StartedAt) || run.Evidence.Path.ObservedAt.After(now) ||
		run.Evidence.Control.CheckedAt.IsZero() || run.Evidence.Control.CheckedAt.Before(run.Result.StartedAt) || run.Evidence.Control.CheckedAt.After(now) {
		return ReasonInvalidTiming
	}
	return ""
}

func validateObserverEvidence(def VersionedDefinition, evidence ObserverEvidence, now time.Time) ReasonCode {
	path := evidence.Path
	control := evidence.Control
	if path.ObserverID == "" || path.ObserverID != control.ObserverID || evidence.ObservedAt.IsZero() || evidence.ObservedAt.After(now) {
		return ReasonObserverUnavailable
	}
	if path.RouteID != def.RouteID {
		return ReasonRouteMismatch
	}
	if path.DNSRouteID != def.DNSRouteID || control.DNSRouteID != path.DNSRouteID {
		return ReasonDNSRouteMismatch
	}
	if path.SourceIP != def.SourceIP || control.SourceIP != path.SourceIP {
		return ReasonSourceIPMismatch
	}
	if _, err := canonicalBrokerHost(path.DNSName); err != nil || len(path.ResolvedIPs) != 1 || !publicEvidenceIP(path.ObservedPublicIP) {
		return ReasonSpoofedEvidence
	}
	if !publicEvidenceIP(path.ResolvedIPs[0]) {
		return ReasonSpoofedEvidence
	}
	if def.ExpectedPublicIP != "" && path.ObservedPublicIP != def.ExpectedPublicIP {
		return ReasonPublicIPMismatch
	}
	if control.Status != StatusPass || control.RouteID != path.RouteID || control.ObservedPublicIP != path.ObservedPublicIP || control.CheckedAt.IsZero() {
		return ReasonPositiveControl
	}
	return ""
}

func normalizeReason(reason, fallback ReasonCode) ReasonCode {
	if reason == "" {
		return fallback
	}
	switch reason {
	case ReasonCAPTCHA, ReasonTimeout, ReasonInvalidResponse, ReasonObserverUnavailable, ReasonPositiveControl,
		ReasonVersionChanged, ReasonDigestChanged, ReasonParametersChanged, ReasonRouteMismatch,
		ReasonDNSRouteMismatch, ReasonSourceIPMismatch, ReasonPublicIPMismatch, ReasonSpoofedEvidence,
		ReasonInvalidTiming, ReasonMissingEvidence:
		return reason
	case ReasonPass, ReasonFailed, ReasonExpired:
		return fallback
	default:
		return fallback
	}
}

func (a Assessment) FreshPass(requirement Requirement, now time.Time) bool {
	if !requirement.Mandatory || a.Status != StatusPass || now.IsZero() || a.Ref != requirement.Ref || a.ObservedAt.IsZero() || a.ObservedAt.After(now) || !now.Before(a.ExpiresAt) {
		return false
	}
	if requirement.MaxAge <= 0 {
		return true
	}
	return now.Sub(a.ObservedAt) <= requirement.MaxAge
}

func (a Assessment) IsUnknown() bool { return a.Status == StatusUnknown }
