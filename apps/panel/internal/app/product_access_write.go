package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func writeProductAccess(ctx context.Context, pool *pgxpool.Pool, p Parts, writers *operatorWriters, clock kernel.Clock, change productAccessChange) (int64, error) {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return 0, err
	}
	var version int64
	var opts pgx.TxOptions
	denying := change.assignment != nil && change.assignment.Denied && !change.assignment.Revoked
	if change.personal != nil || change.dedicated != nil || denying {
		// Denials also compete with AWG grants for this product.
		// Competing assignments can touch different rows while reserving
		// the same personal slot. Reject a stale read of either assignment.
		opts.IsoLevel = pgx.Serializable
	}
	err = pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
		if change.dedicated != nil {
			locked, err := productaccess.TryLock(ctx, tx)
			if err != nil {
				return fmt.Errorf("lock dedicated policy: %w", err)
			}
			if !locked {
				return productaccess.ErrConflict
			}
		} else if err := productaccess.Lock(ctx, tx); err != nil {
			return fmt.Errorf("lock product access: %w", err)
		}
		before, err := productaccess.Load(ctx, tx)
		if err != nil {
			return fmt.Errorf("read prior product access: %w", err)
		}
		affected := productAccessEffects{nodes: make(map[uuid.UUID]bool)}
		label, changed := "product access product", "productAccess.products"
		var reserved exitrights.Lease
		if change.dedicated != nil {
			label, changed = "dedicated node", "productAccess.dedicatedNode"
			var owner uuid.UUID
			version, owner, reserved, err = writeDedicatedChange(ctx, tx, before, change, exitrights.NewStore(pool))
			affected.users = []uuid.UUID{owner}
		} else if change.personal != nil {
			label, changed = "personal source", "productAccess.personalSource"
			var owner uuid.UUID
			version, owner, err = writePersonalChange(ctx, tx, before, change, clock.Now())
			affected.users = []uuid.UUID{owner}
		} else if a := change.assignment; a != nil {
			label, changed = "product access assignment", "productAccess.assignments"
			if err := affected.assignmentOwners(before, *a); err != nil {
				return err
			}
			// WriteAssignment validates the live product and user or squad in tx.
			version, err = productaccess.WriteAssignment(ctx, tx, *a, change.expected)
		} else {
			var bindings []productaccess.Binding
			bindings, err = productaccess.ResolveBindings(ctx, tx, change.bindingIDs)
			if err != nil {
				return fmt.Errorf("resolve product bindings: %w", err)
			}
			if len(bindings) != len(change.bindingIDs) {
				return productaccess.ErrNotFound
			}
			for i := range bindings {
				bindings[i].ProductID = change.id
				bindings[i].Active = true
			}
			affected.productNodes(before, change.id, bindings)
			version, err = productaccess.WriteProduct(ctx, tx, change.id, change.expected, bindings)
		}
		if err != nil {
			return fmt.Errorf("write product access: %w", err)
		}
		if denying {
			affected.deniedProduct = change.assignment.ProductID
		}
		if err := affected.enqueue(ctx, tx, writers, before); err != nil {
			return err
		}
		detail, err := json.Marshal(map[string][]string{"changed": {changed}})
		if err != nil {
			return fmt.Errorf("encode product access audit: %w", err)
		}
		if err := journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{
			Action: "settings.update", Actor: actor, Outcome: "ok", Detail: detail,
			Target: journal.Party{Kind: "settings", ID: &change.id, Label: label},
		}); err != nil {
			return fmt.Errorf("audit product access: %w", err)
		}
		if change.dedicated != nil && !change.dedicated.revoke {
			return exitrights.NewStore(pool).CheckDedicatedCommit(ctx, tx, reserved)
		}
		return nil
	})
	if err != nil {
		var dbErr *pgconn.PgError
		if opts.IsoLevel == pgx.Serializable && errors.As(err, &dbErr) && (dbErr.Code == "40001" || dbErr.Code == "40P01") {
			return 0, productaccess.ErrConflict
		}
		return 0, fmt.Errorf("commit product access: %w", err)
	}
	if p.refreshSubscriptions != nil {
		p.refreshSubscriptions()
	}
	return version, nil
}

type productAccessEffects struct {
	deniedProduct uuid.UUID
	nodes         map[uuid.UUID]bool
	users         []uuid.UUID
	squads        []uuid.UUID
}

func (e *productAccessEffects) productNodes(before *productaccess.Policy, productID uuid.UUID, bindings []productaccess.Binding) {
	// Load can already mark a disabled or missing binding inactive. Its
	// previous node may still have the old inbound and needs reconciliation.
	for _, b := range before.Bindings {
		if b.ProductID == productID {
			e.nodes[b.NodeID] = true
		}
	}
	for _, b := range bindings {
		e.nodes[b.NodeID] = true
	}
}

func (e *productAccessEffects) assignmentOwners(before *productaccess.Policy, next productaccess.Assignment) error {
	for _, a := range before.Assignments {
		sameOwner := a.ProductID == next.ProductID && a.UserID == next.UserID && a.SquadID == next.SquadID
		if a.ID == next.ID && !sameOwner {
			return productaccess.ErrConflict
		}
		if sameOwner && (a.ID == next.ID || !a.Revoked) && (a.LeaseID != uuid.Nil || a.LeaseVersion != 0 || !a.ExpiresAt.IsZero()) {
			return productaccess.ErrConflict
		}
	}
	// Identity changes are refused, so the old and new owner are the same.
	// Membership fanout reconciles this owner's previous and current nodes.
	if next.UserID != uuid.Nil {
		e.users = []uuid.UUID{next.UserID}
	} else {
		e.squads = []uuid.UUID{next.SquadID}
	}
	return nil
}

// A worker can already have persisted a pending source and be about to send
// it. A concurrent squad denial or binding change must not commit between
// that decision and the agent call. Only lock users with a source to deliver.
func fenceSourceDeliveries(ctx context.Context, tx pgx.Tx, before *productaccess.Policy, users []uuid.UUID) error {
	owners := make(map[uuid.UUID]bool)
	for _, a := range before.Assignments {
		if a.UserID != uuid.Nil && a.LeaseID != uuid.Nil && !a.Revoked && !a.Denied {
			owners[a.UserID] = true
		}
	}
	for _, user := range users {
		if !owners[user] {
			continue
		}
		ok, err := subscribers.TryMembershipWrite(ctx, tx, user)
		if err != nil {
			return fmt.Errorf("fence product source delivery: %w", err)
		}
		if !ok {
			return productaccess.ErrConflict
		}
	}
	return nil
}

func (e *productAccessEffects) enqueue(ctx context.Context, tx pgx.Tx, writers *operatorWriters, before *productaccess.Policy) error {
	nodes := slices.SortedFunc(maps.Keys(e.nodes), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	users, err := productaccess.AffectedUsers(ctx, tx, nodes, e.users, e.squads)
	if err != nil {
		return fmt.Errorf("resolve affected product access users: %w", err)
	}
	if e.deniedProduct != uuid.Nil {
		if err := exitrights.RevokeAWGProductGrants(ctx, tx, e.deniedProduct, users); err != nil {
			return fmt.Errorf("apply AWG product denial: %w", err)
		}
	}
	if err := fenceSourceDeliveries(ctx, tx, before, users); err != nil {
		return err
	}
	for _, id := range nodes {
		if err := writers.nodes.EnqueueInboundSync(ctx, tx, id); err != nil {
			return fmt.Errorf("queue product access inbound sync: %w", err)
		}
	}
	for _, id := range users {
		if err := writers.nodes.EnqueueMembership(ctx, tx, id); err != nil {
			return fmt.Errorf("queue product access membership: %w", err)
		}
	}
	return nil
}
