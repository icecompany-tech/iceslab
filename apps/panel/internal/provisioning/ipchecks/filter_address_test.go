package ipchecks

import (
	"errors"
	"testing"
	"time"
)

func TestFilterNewAddressAssignmentsUsesIndependentReferencesAndKeepsExisting(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	first := mustVersionedDefinition(t)
	secondDefinition := testDefinition()
	secondDefinition.AddressID = "address-02"
	second := mustVersionedDefinitionFrom(t, secondDefinition)
	requirements := map[string]AddressCheckRequirement{
		first.AddressID:  addressRequirement(first, "10.77.0.11", "1.1.1.1", true, true),
		second.AddressID: addressRequirement(second, "10.77.0.12", "8.8.8.8", true, true),
	}
	candidates := []AddressAssignmentCandidate{
		{AssignmentCandidate: AssignmentCandidate{ID: "existing", Existing: true}, Ref: first.Ref(), LocalIP: "10.77.0.99", PublicIP: "1.1.1.1"},
		{AssignmentCandidate: AssignmentCandidate{ID: "new-first"}, Ref: first.Ref(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"},
		{AssignmentCandidate: AssignmentCandidate{ID: "new-second"}, Ref: second.Ref(), LocalIP: "10.77.0.12", PublicIP: "8.8.8.8"},
	}
	assessments := map[CheckRef]Assessment{
		first.Ref():  passingAddressAssessment(first.Ref(), "10.77.0.11", "1.1.1.1", now),
		second.Ref(): passingAddressAssessment(second.Ref(), "10.77.0.12", "8.8.8.8", now),
	}
	filtered, err := FilterNewAddressAssignments(candidates, requirements, assessments, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(filtered); !equalStrings(got, []string{"existing", "new-first", "new-second"}) {
		t.Fatalf("filtered IDs=%v", got)
	}
}

func TestFilterNewAddressAssignmentsRejectsReplayVersionAndIPChanges(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	current := mustVersionedDefinition(t)
	current.Version = 2
	current.Digest, _ = current.Definition.Digest()
	old := mustVersionedDefinition(t)
	secondDefinition := testDefinition()
	secondDefinition.AddressID = "address-02"
	second := mustVersionedDefinitionFrom(t, secondDefinition)
	thirdDefinition := testDefinition()
	thirdDefinition.AddressID = "address-03"
	third := mustVersionedDefinitionFrom(t, thirdDefinition)
	requirement := addressRequirement(current, "10.77.0.11", "1.1.1.1", true, true)
	secondRequirement := addressRequirement(second, "10.77.0.12", "8.8.8.8", true, true)
	thirdRequirement := addressRequirement(third, "10.77.0.13", "1.1.1.1", true, true)
	candidates := []AddressAssignmentCandidate{
		{AssignmentCandidate: AssignmentCandidate{ID: "old-version"}, Ref: old.Ref(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"},
		{AssignmentCandidate: AssignmentCandidate{ID: "old-nat"}, Ref: current.Ref(), LocalIP: "10.77.0.11", PublicIP: "8.8.8.8"},
		{AssignmentCandidate: AssignmentCandidate{ID: "wrong-address"}, Ref: CheckRef{Check: current.Check, NodeID: current.NodeID, AddressID: "address-02", Version: current.Version, Digest: current.Digest}, LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"},
		{AssignmentCandidate: AssignmentCandidate{ID: "bad-assessment"}, Ref: second.Ref(), LocalIP: "10.77.0.12", PublicIP: "8.8.8.8"},
		{AssignmentCandidate: AssignmentCandidate{ID: "stale"}, Ref: third.Ref(), LocalIP: "10.77.0.13", PublicIP: "1.1.1.1"},
		{AssignmentCandidate: AssignmentCandidate{ID: "valid"}, Ref: current.Ref(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"},
	}
	stale := passingAddressAssessment(third.Ref(), "10.77.0.13", "1.1.1.1", now)
	stale.ExpiresAt = now.Add(-time.Second)
	assessments := map[CheckRef]Assessment{
		current.Ref(): passingAddressAssessment(current.Ref(), "10.77.0.11", "1.1.1.1", now),
		second.Ref():  passingAddressAssessment(second.Ref(), "10.77.0.12", "1.1.1.1", now),
		third.Ref():   stale,
	}
	filtered, err := FilterNewAddressAssignments(candidates, map[string]AddressCheckRequirement{current.AddressID: requirement, second.AddressID: secondRequirement, third.AddressID: thirdRequirement}, assessments, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(filtered); len(got) != 1 || got[0] != "valid" {
		t.Fatalf("filtered IDs=%v", got)
	}
}

func TestFilterNewAddressAssignmentsMandatoryStartsAfterPublication(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	def := mustVersionedDefinition(t)
	candidate := AddressAssignmentCandidate{AssignmentCandidate: AssignmentCandidate{ID: "observe"}, Ref: def.Ref(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"}
	unpublished := addressRequirement(def, candidate.LocalIP, candidate.PublicIP, false, true)
	if _, err := FilterNewAddressAssignments([]AddressAssignmentCandidate{candidate}, map[string]AddressCheckRequirement{def.AddressID: unpublished}, nil, now); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("unpublished mandatory error=%v", err)
	}
	published := addressRequirement(def, candidate.LocalIP, candidate.PublicIP, true, false)
	filtered, err := FilterNewAddressAssignments([]AddressAssignmentCandidate{candidate}, map[string]AddressCheckRequirement{def.AddressID: published}, nil, now)
	if err != nil || len(filtered) != 1 {
		t.Fatalf("published observe filtered=%v err=%v", filtered, err)
	}
	published.Mandatory = true
	filtered, err = FilterNewAddressAssignments([]AddressAssignmentCandidate{candidate}, map[string]AddressCheckRequirement{def.AddressID: published}, nil, now)
	if err != nil || len(filtered) != 0 {
		t.Fatalf("published mandatory without pass filtered=%v err=%v", filtered, err)
	}
	filtered, err = FilterNewAddressAssignments([]AddressAssignmentCandidate{candidate}, map[string]AddressCheckRequirement{def.AddressID: published}, map[CheckRef]Assessment{def.Ref(): passingAddressAssessment(def.Ref(), candidate.LocalIP, candidate.PublicIP, now)}, now)
	if err != nil || len(filtered) != 1 {
		t.Fatalf("published mandatory with pass filtered=%v err=%v", filtered, err)
	}
}

func TestFilterNewAddressAssignmentsRejectsDuplicateIDsAndInvalidRequirements(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	def := mustVersionedDefinition(t)
	candidate := AddressAssignmentCandidate{AssignmentCandidate: AssignmentCandidate{ID: "duplicate"}, Ref: def.Ref(), LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"}
	_, err := FilterNewAddressAssignments([]AddressAssignmentCandidate{candidate, candidate}, nil, nil, now)
	if !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("duplicate error=%v", err)
	}
	bad := addressRequirement(def, candidate.LocalIP, candidate.PublicIP, true, true)
	bad.Ref.AddressID = "address-02"
	if _, err := FilterNewAddressAssignments(nil, map[string]AddressCheckRequirement{def.AddressID: bad}, nil, now); !errors.Is(err, ErrInvalidEvidence) {
		t.Fatalf("invalid requirement error=%v", err)
	}
}

func addressRequirement(def VersionedDefinition, localIP, publicIP string, published, mandatory bool) AddressCheckRequirement {
	return AddressCheckRequirement{Requirement: Requirement{Ref: def.Ref(), Mandatory: mandatory, MaxAge: time.Minute}, LocalIP: localIP, PublicIP: publicIP, Published: published}
}

func passingAddressAssessment(ref CheckRef, localIP, publicIP string, now time.Time) Assessment {
	return Assessment{Ref: ref, Status: StatusPass, SourceIP: localIP, ObservedPublicIP: publicIP, ObservedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute)}
}

func candidateIDs(candidates []AssignmentCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.ID)
	}
	return ids
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}
