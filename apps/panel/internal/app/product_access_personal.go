package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

type personalChange struct {
	pair          *exitrights.PairChange
	leaseID       uuid.UUID
	leaseVersion  int64
	revoke        bool
	sharedAddress string
	poolRevision  int64
}

func parsePersonalChange(in *productAccessInput) (productAccessChange, bool) {
	id, valid := productAccessID(in.ID)
	f, ok := productAccessFields(in.RawBody)
	var expected int64
	var action string
	if !valid || !ok || json.Unmarshal(f["expectedVersion"], &expected) != nil || expected <= 0 || expected == math.MaxInt64 ||
		json.Unmarshal(f["action"], &action) != nil {
		return productAccessChange{}, false
	}
	p := &personalChange{}
	switch action {
	case "attach":
		var lease string
		if len(f) != 4 || json.Unmarshal(f["leaseId"], &lease) != nil || json.Unmarshal(f["leaseVersion"], &p.leaseVersion) != nil || p.leaseVersion <= 0 {
			return productAccessChange{}, false
		}
		p.leaseID, ok = productAccessID(lease)
		if !ok || lease != p.leaseID.String() || productaccess.IsSharedTicket(p.leaseID) {
			return productAccessChange{}, false
		}
	case "attachShared":
		if len(f) != 4 || !readSharedPoolID(f["addressId"], &p.sharedAddress) ||
			json.Unmarshal(f["expectedRevision"], &p.poolRevision) != nil || p.poolRevision <= 0 {
			return productAccessChange{}, false
		}
	case "pausePair", "renewPausedPair", "resumePair":
		p.pair = parsePairChange(action, f)
		if p.pair == nil {
			return productAccessChange{}, false
		}
	case "revoke":
		if len(f) != 2 {
			return productAccessChange{}, false
		}
		p.revoke = true
	default:
		return productAccessChange{}, false
	}
	return productAccessChange{id: id, expected: expected, personal: p}, true
}

// A private assignment can only narrow an existing user grant. Its owner,
// product, credential and source address never come from the request.
func writePersonalChange(ctx context.Context, tx pgx.Tx, before *productaccess.Policy, change productAccessChange, now time.Time) (int64, uuid.UUID, error) {
	var current productaccess.Assignment
	for _, a := range before.Assignments {
		if a.ID == change.id {
			current = a
			break
		}
	}
	if current.ID == uuid.Nil {
		return 0, uuid.Nil, productaccess.ErrNotFound
	}
	if current.Version != change.expected || current.UserID == uuid.Nil || current.SquadID != uuid.Nil || current.Revoked {
		return 0, uuid.Nil, productaccess.ErrConflict
	}
	// Source delivery holds the matching session read lock through the
	// remote ACK and its durable confirmation. Serialize the operator change
	// with that interval so a queued revoke cannot precede an older send.
	if err := subscribers.LockMembership(ctx, tx, current.UserID); err != nil {
		return 0, uuid.Nil, fmt.Errorf("lock source owner: %w", err)
	}
	p := change.personal
	if p.pair != nil {
		next, err := changePairedSource(ctx, tx, current, *p.pair)
		if err != nil {
			return 0, uuid.Nil, err
		}
		current.LeaseVersion = next
		p.leaseID, p.leaseVersion = current.LeaseID, next
	} else if p.revoke {
		if current.LeaseID == uuid.Nil || current.LeaseVersion <= 0 {
			return 0, uuid.Nil, productaccess.ErrConflict
		}
		// Revoking only the assignment would orphan an exclusive VPS claim.
		if !productaccess.IsSharedTicket(current.LeaseID) {
			state, _, err := exitrights.DedicatedAssignmentState(ctx, tx, dedicatedOwner(current), current.LeaseID)
			if err != nil {
				return 0, uuid.Nil, dedicatedFailure(err)
			}
			if state != "" {
				return 0, uuid.Nil, productaccess.ErrConflict
			}
		}
		current.Revoked = true
	} else {
		if current.Denied || current.LeaseID != uuid.Nil || current.LeaseVersion != 0 || !current.ExpiresAt.IsZero() {
			return 0, uuid.Nil, productaccess.ErrConflict
		}
		if p.sharedAddress != "" {
			ticket, err := prepareSharedTicket(ctx, tx, current, p, now)
			if err != nil {
				return 0, uuid.Nil, err
			}
			p.leaseID, p.leaseVersion = ticket, p.poolRevision
		}
		// Revocation fences the lease itself. A new assignment ID must
		// not let a previously withdrawn source reach the agent again.
		for _, prior := range before.Assignments {
			if prior.LeaseID == p.leaseID && prior.Revoked {
				return 0, uuid.Nil, productaccess.ErrConflict
			}
		}
		current.LeaseID, current.LeaseVersion = p.leaseID, p.leaseVersion
	}
	version, err := productaccess.WriteAssignment(ctx, tx, current, change.expected)
	if err != nil {
		return 0, uuid.Nil, fmt.Errorf("write personal source assignment: %w", err)
	}
	if p.revoke || (p.pair != nil && p.pair.Action != "resumePair") {
		return version, current.UserID, nil
	}
	// Verify the tentative assignment in this transaction. No network call or
	// receipt is made here. The delivery worker allocates its own revision.
	for _, b := range before.Bindings {
		if b.ProductID != current.ProductID || !b.Active {
			continue
		}
		_, proof, err := resolvePersonalCommand(ctx, tx, current.UserID, b.BindingID, b.NodeID, version, now)
		if err == nil && proof.AssignmentID == current.ID && proof.AssignmentVersion == version &&
			proof.LeaseID == p.leaseID && proof.LeaseVersion == p.leaseVersion {
			return version, current.UserID, nil
		}
		break
	}
	return 0, uuid.Nil, productaccess.ErrConflict
}

func personalChangeSchema() *huma.RequestBody {
	shape := func(action string) *huma.Schema {
		obj := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{
			"action":          {Type: "string", Enum: []any{action}},
			"expectedVersion": {Type: "integer", Format: "int64", Minimum: new(1.0)},
		}, Required: []string{"action", "expectedVersion"}}
		if action == "pausePair" || action == "renewPausedPair" || action == "resumePair" {
			pairChangeFields(obj, action)
		}
		if action == "attach" {
			obj.Properties["leaseId"] = &huma.Schema{Type: "string", Format: "uuid"}
			obj.Properties["leaseVersion"] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0)}
			obj.Required = append(obj.Required, "leaseId", "leaseVersion")
		}
		if action == "attachShared" {
			obj.Properties["addressId"] = &huma.Schema{Type: "string", Format: "uuid"}
			obj.Properties["expectedRevision"] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0)}
			obj.Required = append(obj.Required, "addressId", "expectedRevision")
		}
		return obj
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{shape("attach"), shape("attachShared"), shape("revoke"), shape("pausePair"), shape("renewPausedPair"), shape("resumePair")}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
