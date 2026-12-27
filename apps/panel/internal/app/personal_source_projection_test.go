package app

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalSourceProjectionRequiresCurrentReceipt(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	b := productaccess.Binding{ProductID: uuid.New(), BindingID: uuid.New(), NodeID: uuid.New(), ProfileID: uuid.New(), Active: true, Version: 4}
	a := productaccess.Assignment{ID: uuid.New(), ProductID: b.ProductID, UserID: uuid.New(), LeaseID: uuid.New(), LeaseVersion: 7, Version: 2}
	r := productaccess.PersonalReceipt{
		AssignmentID: a.ID, BindingID: b.BindingID, NodeID: b.NodeID, UserID: a.UserID, LeaseID: a.LeaseID,
		XrayUUID: uuid.New(), AddressID: uuid.New(), AssignmentVersion: a.Version, BindingVersion: b.Version,
		LeaseVersion: a.LeaseVersion, Revision: 8, ExpiresAt: now.Add(20 * time.Second).UnixMilli(),
	}
	plain := &productaccess.Policy{Bindings: []productaccess.Binding{b}, Assignments: []productaccess.Assignment{{ID: a.ID, UserID: a.UserID, ProductID: b.ProductID, Version: 2}}}
	if err := projectPersonalSources(t.Context(), nil, plain, now); err != nil {
		t.Fatal("ordinary policy should require no receipt query")
	}
	type receipt = productaccess.PersonalReceipt
	for _, name := range []string{"exact", "longer window", "missing", "pending", "expired", "duplicate", "revoked", "denied", "stale lease", "changed user", "changed node", "changed binding", "changed binding version", "changed assignment", "changed assignment version", "changed credential", "changed lease", "changed address", "changed revision", "earlier deadline", "resolution failed", "current pending"} {
		t.Run(name, func(t *testing.T) {
			saved, current := r, r
			row := a
			var failure error
			switch name {
			case "longer window":
				current.ExpiresAt++
			case "pending":
				saved.Pending = true
			case "expired":
				saved.ExpiresAt = now.UnixMilli()
			case "revoked":
				row.Revoked = true
			case "denied":
				row.Denied = true
			case "stale lease":
				row.LeaseVersion++
			case "changed user":
				current.UserID = uuid.New()
			case "changed node":
				current.NodeID = uuid.New()
			case "changed binding":
				current.BindingID = uuid.New()
			case "changed binding version":
				current.BindingVersion++
			case "changed assignment":
				current.AssignmentID = uuid.New()
			case "changed assignment version":
				current.AssignmentVersion++
			case "changed credential":
				current.XrayUUID = uuid.New()
			case "changed lease":
				current.LeaseID = uuid.New()
			case "changed address":
				current.AddressID = uuid.New()
			case "changed revision":
				current.Revision++
			case "earlier deadline":
				current.ExpiresAt--
			case "resolution failed":
				failure = errors.New("unavailable")
			case "current pending":
				current.Pending = true
			}
			receipts := []receipt{saved}
			if name == "duplicate" {
				receipts = append(receipts, r)
			}
			if name == "missing" {
				receipts = nil
			}
			source := []productaccess.Assignment{row}
			p := &productaccess.Policy{Bindings: []productaccess.Binding{b}, Assignments: source}
			projectPersonalReceipts(p, receipts, now, func(got receipt) (receipt, error) {
				if got != saved || got.Pending {
					t.Fatal("wrong resolution candidate")
				}
				return current, failure
			})
			if source[0] != row {
				t.Fatal("modified original policy")
			}
			if name == "exact" || name == "longer window" {
				row.PersonalBindingID, row.PersonalUntil = b.BindingID, r.ExpiresAt
			}
			if p.Assignments[0] != row {
				t.Fatal("wrong personal projection or expanded deadline")
			}
		})
	}
}
