package snapshot

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// WireFormat preserves the legacy wire when there are no managed bindings.
// A v1 reader would skip product records and serve the hosts without restrictions.
func (s Snapshot) WireFormat() int {
	if s.ProductAccess != nil && len(s.ProductAccess.Bindings) > 0 {
		return ProductAccessFormat
	}
	return FormatVersion
}

// ValidateProductAccess checks the shape of a complete catalog before publishing
// or indexing it. Policy decisions remain in the owning contract.
func ValidateProductAccess(p *productaccess.Policy) error {
	if p == nil {
		return nil
	}
	bindings := make(map[uuid.UUID]productaccess.Binding, len(p.Bindings))
	for _, row := range p.Bindings {
		if row.ProductID == uuid.Nil || row.BindingID == uuid.Nil || row.NodeID == uuid.Nil ||
			row.ProfileID == uuid.Nil || row.Version <= 0 || bindings[row.BindingID].BindingID != uuid.Nil {
			return fmt.Errorf("%w: invalid managed product binding", ErrBroken)
		}
		bindings[row.BindingID] = row
	}
	assignments := make(map[uuid.UUID]bool, len(p.Assignments))
	for _, row := range p.Assignments {
		if row.ID == uuid.Nil || row.ProductID == uuid.Nil || (row.UserID == uuid.Nil) == (row.SquadID == uuid.Nil) ||
			row.Version <= 0 || (row.LeaseID == uuid.Nil && row.LeaseVersion != 0) ||
			(row.LeaseID != uuid.Nil && row.LeaseVersion <= 0) || assignments[row.ID] {
			return fmt.Errorf("%w: invalid product assignment", ErrBroken)
		}
		if row.PersonalBindingID != uuid.Nil || row.PersonalUntil != 0 {
			binding := bindings[row.PersonalBindingID]
			if !binding.Active || binding.ProductID != row.ProductID || row.UserID == uuid.Nil ||
				row.Denied || row.Revoked || row.LeaseID == uuid.Nil || row.PersonalUntil <= 0 ||
				(!row.ExpiresAt.IsZero() && row.PersonalUntil > row.ExpiresAt.UnixMilli()) {
				return fmt.Errorf("%w: invalid personal source proof", ErrBroken)
			}
		}
		assignments[row.ID] = true
	}
	return nil
}

type productAccessCatalog struct {
	Kind        string `json:"kind"`
	Bindings    *int   `json:"bindings"`
	Assignments *int   `json:"assignments"`
}

type productAccessBinding struct {
	Kind string                `json:"kind"`
	Row  productaccess.Binding `json:"binding"`
}

// Required fields that would otherwise take permissive defaults are pointers
// when reading. Missing or null flags must not erase a denial or revocation.
type productBindingFields struct {
	productaccess.Binding
	Active *bool
}

type productAssignmentFields struct {
	productaccess.Assignment
	Denied            *bool
	Revoked           *bool
	ExpiresAt         *time.Time
	LeaseID           *uuid.UUID
	LeaseVersion      *int64
	PersonalBindingID json.RawMessage
	PersonalUntil     json.RawMessage
}

type productAccessAssignment struct {
	Kind string                   `json:"kind"`
	Row  productaccess.Assignment `json:"assignment"`
}

func writeProductAccess(enc *json.Encoder, p *productaccess.Policy) error {
	if err := ValidateProductAccess(p); err != nil {
		return err
	}
	if p == nil || len(p.Bindings) == 0 {
		return nil
	}
	bindings, assignments := len(p.Bindings), len(p.Assignments)
	if err := enc.Encode(productAccessCatalog{"productAccess", &bindings, &assignments}); err != nil {
		return fmt.Errorf("encode product access catalog: %w", err)
	}
	for _, binding := range p.Bindings {
		if err := enc.Encode(productAccessBinding{"productBinding", binding}); err != nil {
			return fmt.Errorf("encode product binding: %w", err)
		}
	}
	for _, assignment := range p.Assignments {
		assignment.ExpiresAt = assignment.ExpiresAt.UTC()
		if err := enc.Encode(productAccessAssignment{"productAssignment", assignment}); err != nil {
			return fmt.Errorf("encode product assignment: %w", err)
		}
	}
	return nil
}

type productAccessReader struct {
	policy   productaccess.Policy
	expected productAccessCatalog
}

func (r *productAccessReader) read(kind string, data []byte) error {
	switch kind {
	case "productAccess":
		var catalog productAccessCatalog
		if r.expected.Bindings != nil || json.Unmarshal(data, &catalog) != nil ||
			catalog.Bindings == nil || catalog.Assignments == nil || *catalog.Bindings <= 0 || *catalog.Assignments < 0 {
			return fmt.Errorf("%w: invalid product access catalog", ErrBroken)
		}
		r.expected = catalog
	case "productBinding":
		var line struct {
			Row productBindingFields `json:"binding"`
		}
		if r.expected.Bindings == nil || len(r.policy.Bindings) >= *r.expected.Bindings || json.Unmarshal(data, &line) != nil || line.Row.Active == nil {
			return fmt.Errorf("%w: unexpected product binding", ErrBroken)
		}
		binding := line.Row.Binding
		binding.Active = *line.Row.Active
		r.policy.Bindings = append(r.policy.Bindings, binding)
	case "productAssignment":
		var line struct {
			Row productAssignmentFields `json:"assignment"`
		}
		if r.expected.Assignments == nil || len(r.policy.Assignments) >= *r.expected.Assignments || json.Unmarshal(data, &line) != nil ||
			line.Row.Denied == nil || line.Row.Revoked == nil || line.Row.ExpiresAt == nil ||
			line.Row.LeaseID == nil || line.Row.LeaseVersion == nil {
			return fmt.Errorf("%w: unexpected product assignment", ErrBroken)
		}
		assignment := line.Row.Assignment
		assignment.LeaseID, assignment.LeaseVersion = *line.Row.LeaseID, *line.Row.LeaseVersion
		if line.Row.PersonalBindingID != nil || line.Row.PersonalUntil != nil {
			if json.Unmarshal(line.Row.PersonalBindingID, &assignment.PersonalBindingID) != nil ||
				json.Unmarshal(line.Row.PersonalUntil, &assignment.PersonalUntil) != nil ||
				assignment.PersonalBindingID == uuid.Nil || assignment.PersonalUntil <= 0 {
				return fmt.Errorf("%w: incomplete personal source proof", ErrBroken)
			}
		}
		assignment.Denied, assignment.Revoked, assignment.ExpiresAt = *line.Row.Denied, *line.Row.Revoked, *line.Row.ExpiresAt
		r.policy.Assignments = append(r.policy.Assignments, assignment)
	}
	return nil
}

func (r *productAccessReader) complete() (*productaccess.Policy, error) {
	if r.expected.Bindings == nil || len(r.policy.Bindings) != *r.expected.Bindings ||
		len(r.policy.Assignments) != *r.expected.Assignments {
		return nil, fmt.Errorf("%w: incomplete product access catalog", ErrBroken)
	}
	if err := ValidateProductAccess(&r.policy); err != nil {
		return nil, err
	}
	return &r.policy, nil
}
