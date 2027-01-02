package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Project only into the subscription snapshot. The node admission policy and the
// operator catalog must continue to treat every leased assignment as private.
func projectPersonalSources(ctx context.Context, tx pgx.Tx, policy *productaccess.Policy, now time.Time) error {
	if policy == nil || !slices.ContainsFunc(policy.Assignments, func(a productaccess.Assignment) bool {
		return a.LeaseID != uuid.Nil && !a.Denied && !a.Revoked && (a.ExpiresAt.IsZero() || now.Before(a.ExpiresAt))
	}) {
		return nil
	}
	receipts, err := productaccess.ListPersonalReceipts(ctx, tx)
	if err != nil {
		return fmt.Errorf("read personal source receipts: %w", err)
	}
	projectPersonalReceipts(policy, receipts, now, func(saved productaccess.PersonalReceipt) (productaccess.PersonalReceipt, error) {
		// A failed statement would otherwise abort the whole PostgreSQL
		// snapshot. A nested pgx transaction is a savepoint on the same read.
		var current productaccess.PersonalReceipt
		err := pgx.BeginFunc(ctx, tx, func(check pgx.Tx) error {
			var checkErr error
			_, current, checkErr = resolvePersonalCommand(ctx, check, saved.UserID, saved.BindingID, saved.NodeID, saved.Revision, now)
			return checkErr
		})
		if err != nil {
			return productaccess.PersonalReceipt{}, fmt.Errorf("resolve personal source: %w", err)
		}
		return current, nil
	})
	return nil
}

func projectPersonalReceipts(policy *productaccess.Policy, receipts []productaccess.PersonalReceipt, now time.Time, resolve func(productaccess.PersonalReceipt) (productaccess.PersonalReceipt, error)) {
	byAssignment := make(map[uuid.UUID]productaccess.PersonalReceipt, len(receipts))
	for _, saved := range receipts {
		if _, duplicate := byAssignment[saved.AssignmentID]; duplicate {
			// A single assignment cannot select two different bindings.
			byAssignment[saved.AssignmentID] = productaccess.PersonalReceipt{}
			continue
		}
		byAssignment[saved.AssignmentID] = saved
	}
	bindings := make(map[uuid.UUID]productaccess.Binding, len(policy.Bindings))
	for _, b := range policy.Bindings {
		bindings[b.BindingID] = b
	}
	policy.Assignments = slices.Clone(policy.Assignments)
	for i := range policy.Assignments {
		a := &policy.Assignments[i]
		a.PersonalBindingID, a.PersonalUntil = uuid.Nil, 0
		r, ok := byAssignment[a.ID]
		if !ok || r.Pending || r.AssignmentID == uuid.Nil || a.Denied || a.Revoked || a.SquadID != uuid.Nil ||
			r.UserID == uuid.Nil || r.UserID != a.UserID || r.LeaseID == uuid.Nil || r.LeaseID != a.LeaseID ||
			r.LeaseVersion <= 0 || r.LeaseVersion != a.LeaseVersion || r.AssignmentVersion != a.Version ||
			r.Revision <= 0 || r.XrayUUID == uuid.Nil || r.AddressID == uuid.Nil ||
			r.ExpiresAt <= now.UnixMilli() || r.ExpiresAt > now.Add(wire.PersonalSourceMaxRemain).UnixMilli() ||
			(!a.ExpiresAt.IsZero() && r.ExpiresAt > a.ExpiresAt.UnixMilli()) {
			continue
		}
		b := bindings[r.BindingID]
		if !b.Active || b.NodeID != r.NodeID || b.ProductID != a.ProductID || b.Version != r.BindingVersion {
			continue
		}
		// Re-read authorization, inventory, credentials and lease in the same
		// transaction. A per-user refusal never authorizes the missing route.
		current, err := resolve(r)
		if err != nil || current.ExpiresAt < r.ExpiresAt {
			continue
		}
		// Revalidation may predict a longer window. Only the original ACK
		// proves an installed deadline, and all other fields must match.
		current.ExpiresAt = r.ExpiresAt
		if current == r {
			a.PersonalBindingID, a.PersonalUntil = r.BindingID, r.ExpiresAt
		}
	}
}
