package contract

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// ErrPersonalSourceDenied covers a missing, denied or ambiguous grant.
var ErrPersonalSourceDenied = errors.New("personal source access denied")

func (r bindingReach) personalSourceGrant(userID, bindingID, nodeID uuid.UUID, groups []uuid.UUID, now time.Time) (productaccess.Assignment, error) {
	binding, ok := r.personalSourceBinding(bindingID, nodeID)
	if !ok || !slices.ContainsFunc(groups, func(groupID uuid.UUID) bool {
		return slices.ContainsFunc(r.bySquad[groupID], func(b catalog.ServedBinding) bool {
			return b.ID == bindingID && b.NodeID == nodeID && b.ProfileID == binding.ProfileID && b.Protocol == "xray" && len(b.HostIDs) != 0
		})
	}) {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}
	return personalSourceAssignment(r.products.Assignments, binding.ProductID, userID, groups, now)
}

func (r bindingReach) personalSourceBinding(bindingID, nodeID uuid.UUID) (productaccess.Binding, bool) {
	if r.products == nil {
		return productaccess.Binding{}, false
	}
	var selected productaccess.Binding
	for _, b := range r.products.Bindings {
		if b.BindingID != bindingID {
			continue
		}
		if selected.BindingID != uuid.Nil {
			return productaccess.Binding{}, false
		}
		selected = b
	}
	return selected, selected.Active && selected.NodeID == nodeID &&
		selected.ProductID != uuid.Nil && selected.ProfileID != uuid.Nil && selected.Version > 0
}

func personalSourceAssignment(rows []productaccess.Assignment, productID, userID uuid.UUID, groups []uuid.UUID, now time.Time) (productaccess.Assignment, error) {
	var selected productaccess.Assignment
	for _, row := range rows {
		if row.ProductID != productID || row.Revoked || (!row.ExpiresAt.IsZero() && !now.Before(row.ExpiresAt)) {
			continue
		}
		userMatch := row.UserID == userID
		if row.Denied && (userMatch || (row.SquadID != uuid.Nil && slices.Contains(groups, row.SquadID))) {
			return productaccess.Assignment{}, ErrPersonalSourceDenied
		}
		if !userMatch || row.SquadID != uuid.Nil || row.LeaseID == uuid.Nil || row.LeaseVersion <= 0 {
			continue
		}
		if row.ID == uuid.Nil || row.Version <= 0 || selected.ID != uuid.Nil {
			return productaccess.Assignment{}, ErrPersonalSourceDenied
		}
		selected = row
	}
	if selected.ID == uuid.Nil {
		return productaccess.Assignment{}, ErrPersonalSourceDenied
	}
	return selected, nil
}

// Binding overrides take precedence over the profile; an omitted or explicit
// null subtype means VLESS in the existing subscription projection.
func personalSourceVLESS(b catalog.PushedBinding) bool {
	if b.Protocol != "xray" || (b.Engine != nil && *b.Engine != "" && *b.Engine != "xray") {
		return false
	}
	var effective json.RawMessage
	for _, raw := range [][]byte{b.Config, b.Overrides} {
		if len(raw) == 0 {
			continue
		}
		var settings map[string]json.RawMessage
		if json.Unmarshal(raw, &settings) != nil {
			return false
		}
		if v, present := settings["subprotocol"]; present {
			effective = v
		}
	}
	if effective == nil || string(effective) == "null" {
		return true
	}
	var name string
	return json.Unmarshal(effective, &name) == nil && name == "vless"
}
