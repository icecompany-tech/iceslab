package ipchecks

import (
	"errors"
	"slices"
	"time"
)

var ErrMandatoryCheckUnavailable = errors.New("mandatory ip check has no fresh pass")

// AddressCheckRequirement is the published check state for one concrete
// address. The key used with FilterNewAddressAssignments must equal Ref.AddressID.
type AddressCheckRequirement struct {
	Requirement
	LocalIP   string
	PublicIP  string
	Published bool
}

// AddressAssignmentCandidate carries the check reference and the current
// interface/NAT pair used to build one new assignment. These values are part of
// the candidate snapshot and are never inferred from another address.
type AddressAssignmentCandidate struct {
	AssignmentCandidate
	Ref      CheckRef
	LocalIP  string
	PublicIP string
}

// FilterNewAddressAssignments applies independent address requirements to a
// batch. New candidates with an unknown address, an old version, or a changed
// local/public IP are rejected. A mandatory check becomes an admission gate
// only after its requirement is published. Existing assignments are preserved
// unchanged, including when their check is stale or unavailable.
func FilterNewAddressAssignments(candidates []AddressAssignmentCandidate, requirements map[string]AddressCheckRequirement, assessments map[CheckRef]Assessment, now time.Time) ([]AssignmentCandidate, error) {
	if now.IsZero() {
		return nil, ErrInvalidEvidence
	}
	for addressID, requirement := range requirements {
		if err := validateAddressRequirement(addressID, requirement); err != nil {
			return nil, err
		}
	}
	filtered := make([]AssignmentCandidate, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if candidate.ID == "" {
			return nil, ErrInvalidEvidence
		}
		if _, exists := seen[candidate.ID]; exists {
			return nil, ErrInvalidEvidence
		}
		seen[candidate.ID] = struct{}{}
		if candidate.Existing {
			filtered = append(filtered, candidate.AssignmentCandidate)
			continue
		}
		requirement, ok := requirements[candidate.Ref.AddressID]
		if !ok || candidate.Ref != requirement.Ref || candidate.LocalIP != requirement.LocalIP || candidate.PublicIP != requirement.PublicIP {
			continue
		}
		if !requirement.Published || !requirement.Mandatory {
			filtered = append(filtered, candidate.AssignmentCandidate)
			continue
		}
		assessment, ok := assessments[candidate.Ref]
		if !ok || assessment.Ref != candidate.Ref || assessment.SourceIP != candidate.LocalIP || assessment.ObservedPublicIP != candidate.PublicIP || !assessment.FreshPass(requirement.Requirement, now) {
			continue
		}
		filtered = append(filtered, candidate.AssignmentCandidate)
	}
	return filtered, nil
}

func validateAddressRequirement(addressID string, requirement AddressCheckRequirement) error {
	if addressID == "" || requirement.Ref.AddressID != addressID ||
		requirement.Ref.Check == "" || requirement.Ref.NodeID == "" || requirement.Ref.Version <= 0 || requirement.Ref.Digest == "" ||
		!validIP(requirement.LocalIP) || !publicEvidenceIP(requirement.PublicIP) || requirement.Mandatory && !requirement.Published {
		return ErrInvalidEvidence
	}
	if err := requirement.validate(); err != nil {
		return err
	}
	return nil
}

// FilterNewAssignments applies an enabled mandatory check only to new
// assignments. Existing assignments are copied through unchanged, even when
// their check is missing or stale; a separate approved policy is required to
// change them.
func FilterNewAssignments(candidates []AssignmentCandidate, requirement Requirement, assessments map[string]Assessment, now time.Time) ([]AssignmentCandidate, error) {
	if err := requirement.validate(); err != nil {
		return nil, err
	}
	filtered := make([]AssignmentCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.ID == "" {
			return nil, ErrInvalidEvidence
		}
		if candidate.Existing || !requirement.Mandatory {
			filtered = append(filtered, candidate)
			continue
		}
		assessment, ok := assessments[candidate.ID]
		if !ok || !assessment.FreshPass(requirement, now) {
			continue
		}
		filtered = append(filtered, candidate)
	}
	return filtered, nil
}

// RequireNewAssignment is the scalar form for callers that already selected
// one candidate. It intentionally has no existing-assignment path.
func RequireNewAssignment(requirement Requirement, assessment Assessment, now time.Time) error {
	if err := requirement.validate(); err != nil {
		return err
	}
	if !assessment.FreshPass(requirement, now) {
		return ErrMandatoryCheckUnavailable
	}
	return nil
}

func CloneCandidates(candidates []AssignmentCandidate) []AssignmentCandidate {
	return slices.Clone(candidates)
}

func (r Requirement) validate() error {
	if r.MaxAge < 0 {
		return ErrInvalidEvidence
	}
	if r.Mandatory && (r.Ref.Check == "" || r.Ref.NodeID == "" || r.Ref.AddressID == "" || r.Ref.Version <= 0 || r.Ref.Digest == "") {
		return ErrInvalidEvidence
	}
	return nil
}
