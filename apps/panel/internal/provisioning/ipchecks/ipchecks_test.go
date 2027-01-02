package ipchecks

import (
	"errors"
	"testing"
	"time"
)

func TestDefinitionDigestBindsVersionAndParameters(t *testing.T) {
	def := testDefinition()
	first, err := def.Digest()
	if err != nil {
		t.Fatal(err)
	}
	def.Params[0], def.Params[1] = def.Params[1], def.Params[0]
	second, err := def.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("parameter order changed digest: %s != %s", first, second)
	}
	def.Version++
	third, err := def.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if third == first {
		t.Fatal("version change did not change digest")
	}
	def.Version--
	def.Params[0].String = "DE"
	fourth, err := def.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if fourth == first {
		t.Fatal("parameter change did not change digest")
	}
}

func TestAssessRequiresIndependentPathAndPositiveControl(t *testing.T) {
	def := mustVersionedDefinition(t)
	run := validRun(t, def)
	assessment, err := Assess(run)
	if err != nil {
		t.Fatal(err)
	}
	if assessment.Status != StatusPass || assessment.Reason != ReasonPass {
		t.Fatalf("assessment=%+v", assessment)
	}
	if assessment.ObserverID != "observer-a" || assessment.SourceIP != def.SourceIP || assessment.RouteID != def.RouteID {
		t.Fatalf("assessment lost path binding: %+v", assessment)
	}

	tests := []struct {
		name   string
		mutate func(*Run)
		status Status
		reason ReasonCode
	}{
		{name: "captcha is unknown", mutate: func(run *Run) { run.Result.Status, run.Result.Reason = StatusUnknown, ReasonCAPTCHA }, status: StatusUnknown, reason: ReasonCAPTCHA},
		{name: "timeout is unknown", mutate: func(run *Run) { run.Result.StartedAt = run.Result.FinishedAt.Add(-2 * def.Timeout) }, status: StatusUnknown, reason: ReasonTimeout},
		{name: "expired is stale", mutate: func(run *Run) { run.Now = run.Result.FinishedAt.Add(def.TTL) }, status: StatusStale, reason: ReasonExpired},
		{name: "source mismatch", mutate: func(run *Run) { run.Evidence.Path.SourceIP = "10.0.0.13" }, status: StatusUnknown, reason: ReasonSourceIPMismatch},
		{name: "route mismatch", mutate: func(run *Run) { run.Evidence.Path.RouteID = "other-route" }, status: StatusUnknown, reason: ReasonRouteMismatch},
		{name: "dns route mismatch", mutate: func(run *Run) { run.Evidence.Path.DNSRouteID = "other-dns" }, status: StatusUnknown, reason: ReasonDNSRouteMismatch},
		{name: "NAT changed", mutate: func(run *Run) {
			run.Evidence.Path.ObservedPublicIP, run.Evidence.Control.ObservedPublicIP = "8.8.4.4", "8.8.4.4"
		}, status: StatusUnknown, reason: ReasonPublicIPMismatch},
		{name: "positive control failed", mutate: func(run *Run) { run.Evidence.Control.Status = StatusFail }, status: StatusUnknown, reason: ReasonPositiveControl},
		{name: "private DNS target", mutate: func(run *Run) { run.Evidence.Path.ResolvedIPs = []string{"10.1.2.3"} }, status: StatusUnknown, reason: ReasonSpoofedEvidence},
		{name: "unbound multiple answers", mutate: func(run *Run) { run.Evidence.Path.ResolvedIPs = []string{"1.1.1.1", "8.8.8.8"} }, status: StatusUnknown, reason: ReasonSpoofedEvidence},
		{name: "invalid observer name", mutate: func(run *Run) { run.Evidence.Path.DNSName = "https://example.test" }, status: StatusUnknown, reason: ReasonSpoofedEvidence},
		{name: "private NAT", mutate: func(run *Run) {
			run.Evidence.Path.ObservedPublicIP, run.Evidence.Control.ObservedPublicIP = "10.1.2.3", "10.1.2.3"
		}, status: StatusUnknown, reason: ReasonSpoofedEvidence},
		{name: "spoofed DNS evidence", mutate: func(run *Run) { run.Evidence.Path.ResolvedIPs = nil }, status: StatusUnknown, reason: ReasonSpoofedEvidence},
		{name: "replayed control before current run", mutate: func(run *Run) { run.Evidence.Control.CheckedAt = run.Result.StartedAt.Add(-time.Second) }, status: StatusUnknown, reason: ReasonInvalidTiming},
		{name: "script failure is fail", mutate: func(run *Run) { run.Result.Status, run.Result.Reason = StatusFail, ReasonFailed }, status: StatusFail, reason: ReasonFailed},
		{name: "version changed", mutate: func(run *Run) { run.Result.Ref.Version++ }, status: StatusUnknown, reason: ReasonVersionChanged},
		{name: "digest changed", mutate: func(run *Run) { run.Result.Ref.Digest = "bad" }, status: StatusUnknown, reason: ReasonDigestChanged},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			copy := run
			copy.Evidence.Path.ResolvedIPs = append([]string(nil), run.Evidence.Path.ResolvedIPs...)
			tc.mutate(&copy)
			assessment, err := Assess(copy)
			if err != nil {
				t.Fatal(err)
			}
			if assessment.Status != tc.status || assessment.Reason != tc.reason {
				t.Fatalf("assessment=%+v, want status=%s reason=%s", assessment, tc.status, tc.reason)
			}
		})
	}
}

func TestAssessRejectsInvalidDefinitionAndMissingObserver(t *testing.T) {
	def := testDefinition()
	versioned, err := NewVersionedDefinition(def)
	if err != nil {
		t.Fatal(err)
	}
	versioned.Digest = "tampered"
	if _, err := Assess(Run{Definition: versioned}); !errors.Is(err, ErrDefinitionDigest) {
		t.Fatalf("tampered definition error=%v", err)
	}
	valid := mustVersionedDefinition(t)
	run := validRun(t, valid)
	run.Evidence.RunID = "other-run"
	assessment, err := Assess(run)
	if err != nil {
		t.Fatal(err)
	}
	if assessment.Status != StatusUnknown || assessment.Reason != ReasonMissingEvidence {
		t.Fatalf("missing observer binding assessment=%+v", assessment)
	}
	for _, sourceIP := range []string{"::ffff:203.0.113.7", "203.0.113.7%eth0"} {
		invalid := testDefinition()
		invalid.SourceIP = sourceIP
		if err := invalid.Validate(); !errors.Is(err, ErrInvalidDefinition) {
			t.Fatalf("non-canonical source %q error=%v", sourceIP, err)
		}
	}
}

func TestFilterNewAssignmentsRequiresFreshPassButPreservesExisting(t *testing.T) {
	def := mustVersionedDefinition(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	requirement := Requirement{Ref: def.Ref(), Mandatory: true, MaxAge: 10 * time.Minute}
	assessments := map[string]Assessment{
		"fresh":  {Ref: def.Ref(), Status: StatusPass, ObservedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)},
		"failed": {Ref: def.Ref(), Status: StatusFail, ObservedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)},
		"stale":  {Ref: def.Ref(), Status: StatusPass, ObservedAt: now.Add(-time.Hour), ExpiresAt: now.Add(-time.Second)},
	}
	input := []AssignmentCandidate{{ID: "fresh"}, {ID: "failed"}, {ID: "stale"}, {ID: "existing", Existing: true}}
	filtered, err := FilterNewAssignments(input, requirement, assessments, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 || filtered[0].ID != "fresh" || filtered[1].ID != "existing" || !filtered[1].Existing {
		t.Fatalf("filtered=%+v", filtered)
	}
	if err := RequireNewAssignment(requirement, assessments["fresh"], now); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(RequireNewAssignment(requirement, assessments["failed"], now), ErrMandatoryCheckUnavailable) {
		t.Fatal("failed result admitted as new assignment")
	}
	optional := requirement
	optional.Mandatory = false
	all, err := FilterNewAssignments(input, optional, nil, now)
	if err != nil || len(all) != len(input) {
		t.Fatalf("optional filter=%+v err=%v", all, err)
	}
	negativeAge := requirement
	negativeAge.MaxAge = -time.Second
	if _, err := FilterNewAssignments(input, negativeAge, assessments, now); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("negative max age error=%v", err)
	}
	emptyRef := requirement
	emptyRef.Ref = CheckRef{}
	if _, err := FilterNewAssignments(input, emptyRef, assessments, now); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("empty mandatory ref error=%v", err)
	}
	otherDef := testDefinition()
	otherDef.AddressID = "ip-03"
	other := mustVersionedDefinitionFrom(t, otherDef)
	withOther := append([]AssignmentCandidate(nil), input...)
	withOther = append(withOther, AssignmentCandidate{ID: "other-address"})
	otherAssessments := map[string]Assessment{"other-address": {Ref: other.Ref(), Status: StatusPass, ObservedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)}}
	filtered, err = FilterNewAssignments(withOther, requirement, otherAssessments, now)
	if err != nil || len(filtered) != 1 || filtered[0].ID != "existing" {
		t.Fatalf("cross-address pass reused: filtered=%+v err=%v", filtered, err)
	}
}

func mustVersionedDefinition(t *testing.T) VersionedDefinition {
	t.Helper()
	return mustVersionedDefinitionFrom(t, testDefinition())
}

func mustVersionedDefinitionFrom(t *testing.T, definition Definition) VersionedDefinition {
	t.Helper()
	versioned, err := NewVersionedDefinition(definition)
	if err != nil {
		t.Fatal(err)
	}
	return versioned
}

func testDefinition() Definition {
	return Definition{
		Schema:           SchemaVersion,
		Check:            "catalog.region",
		Version:          3,
		Mode:             "egress",
		NodeID:           "exit-a",
		AddressID:        "ip-02",
		SourceIP:         "10.0.0.12",
		ExpectedPublicIP: "1.1.1.1",
		RouteID:          "route-egress-a",
		DNSRouteID:       "dns-egress-a",
		Timeout:          5 * time.Second,
		TTL:              6 * time.Hour,
		Params: []Parameter{
			{Name: "region", Kind: ParameterString, String: "CH"},
			{Name: "signals", Kind: ParameterSet, Set: []string{"gemini", "region"}},
		},
	}
}

func validRun(t *testing.T, definition VersionedDefinition) Run {
	t.Helper()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ref := definition.Ref()
	return Run{
		Definition: definition,
		Result: ScriptResult{
			RunID:      "run-a",
			Ref:        ref,
			Status:     StatusPass,
			StartedAt:  now.Add(-time.Second),
			FinishedAt: now.Add(-500 * time.Millisecond),
		},
		Evidence: ObserverEvidence{
			RunID:      "run-a",
			Ref:        ref,
			ObservedAt: now.Add(-400 * time.Millisecond),
			Path: PathProof{
				ObserverID:       "observer-a",
				RouteID:          definition.RouteID,
				SourceIP:         definition.SourceIP,
				DNSRouteID:       definition.DNSRouteID,
				DNSName:          "service.example",
				ResolvedIPs:      []string{"8.8.8.8"},
				ObservedPublicIP: definition.ExpectedPublicIP,
				ObservedAt:       now.Add(-600 * time.Millisecond),
			},
			Control: PositiveControl{
				Status:           StatusPass,
				ObserverID:       "observer-a",
				RouteID:          definition.RouteID,
				SourceIP:         definition.SourceIP,
				DNSRouteID:       definition.DNSRouteID,
				ObservedPublicIP: definition.ExpectedPublicIP,
				CheckedAt:        now.Add(-550 * time.Millisecond),
			},
		},
		Now: now,
	}
}
