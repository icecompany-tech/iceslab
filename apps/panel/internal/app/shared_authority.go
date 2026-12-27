package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// sharedProductBinding is trusted configuration for one pool, independent of
// the request ACL and slots already present in the pool.
type sharedProductBinding struct {
	PoolID    string
	ProductID uuid.UUID
	Protocol  string
}

// The pool is already locked. Waiting for a concurrent product writer could
// deadlock with a worker that holds membership and must persist a receipt.
func trySharedProduct(ctx context.Context, tx pgx.Tx) error {
	ok, err := productaccess.TryLock(ctx, tx)
	if err != nil {
		return fmt.Errorf("lock shared product: %w", err)
	}
	if !ok {
		return exitrights.ErrConflict
	}
	return nil
}

func sharedAuthorization(binding sharedProductBinding) func(context.Context, pgx.Tx, exitrights.Request) error {
	return sharedAuthorizationFor(binding, nil)
}

func sharedAuthorizationFor(binding sharedProductBinding, recovery *sharedRecovery) func(context.Context, pgx.Tx, exitrights.Request) error {
	return func(ctx context.Context, tx pgx.Tx, r exitrights.Request) error {
		if tx == nil || !binding.matches(r) {
			return exitrights.ErrNoAccess
		}
		user, userOK := sharedAuthorityUUID(r.UserID)
		squad, squadOK := sharedAuthorityUUID(r.SquadID)
		if !userOK || !squadOK || !sharedAuthorityClaim(r) {
			return exitrights.ErrNoAccess
		}

		// The store holds the pool lock in a Read Committed transaction. Take
		// the product writer's lock and the membership writer's lock before
		// reading rights, and hold them until the slot mutation commits.
		if err := trySharedProduct(ctx, tx); err != nil {
			return err
		}
		// Never wait with the pool locked: a concurrent source delivery
		// already holds the user's read lock and needs that same pool row.
		locked, err := subscribers.TryMembershipWrite(ctx, tx, user)
		if err != nil {
			return fmt.Errorf("lock shared subscriber: %w", err)
		}
		if !locked {
			return exitrights.ErrConflict
		}

		return verifySharedProductAuthorization(ctx, tx, binding.ProductID, user, squad, r, recovery)
	}
}

func (b sharedProductBinding) matches(r exitrights.Request) bool {
	return b.PoolID != "" && strings.TrimSpace(b.PoolID) == b.PoolID && !strings.ContainsRune(b.PoolID, 0) &&
		b.ProductID != uuid.Nil && b.Protocol == "xray" &&
		r.PoolID == b.PoolID && r.Product == b.ProductID.String() && r.Protocol == b.Protocol
}

func sharedAuthorityUUID(raw string) (uuid.UUID, bool) {
	id, err := uuid.Parse(raw)
	return id, err == nil && id != uuid.Nil && id.String() == raw
}

func sharedAuthorityClaim(r exitrights.Request) bool {
	acl := r.ACL
	// This callback validates either a shared grant or an explicit revoke.
	return acl.BaseProducts[r.Product] != acl.DeniedProducts[r.Product] &&
		!acl.GroupProducts[r.Product] && !acl.PersonalProducts[r.Product]
}

// A recovery request runs serially and holds the product writer lock in
// each transaction. Preview and commit must never share a policy. Checking
// one slot can temporarily clear a ticket or remove a tombstone, so give
// each user private assignment storage. Account and squad reads stay live.
func (r *sharedRecovery) policyFor(ctx context.Context, tx pgx.Tx) (*productaccess.Policy, error) {
	if r == nil || r.policyTx != tx || r.lockedPolicy == nil {
		policy, err := productaccess.Load(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("load recovery policy: %w", err)
		}
		if r == nil {
			return policy, nil
		}
		r.policyTx, r.lockedPolicy = tx, policy
	}
	local := *r.lockedPolicy
	local.Assignments = slices.Clone(local.Assignments)
	return &local, nil
}

func verifySharedProductAuthorization(ctx context.Context, tx pgx.Tx, product, user, squad uuid.UUID, r exitrights.Request, recovery *sharedRecovery) error {
	account, _, found, err := users.NewReader(tx).EndpointUser(ctx, user)
	if err != nil {
		return fmt.Errorf("read shared subscriber: %w", err)
	}
	policy, err := recovery.policyFor(ctx, tx)
	if err != nil {
		return fmt.Errorf("read shared product policy: %w", err)
	}

	if policy.ProductVersion(product) <= 0 || !found || account.ID != user.String() {
		return exitrights.ErrNoAccess
	}

	memberships := make([]uuid.UUID, 0, len(account.SquadIDs))
	for _, raw := range account.SquadIDs {
		id, ok := sharedAuthorityUUID(raw)
		if !ok {
			return exitrights.ErrNoAccess
		}
		memberships = append(memberships, id)
	}
	now := time.Now()
	ended := account.Status == "disabled" || account.Status == "expired" ||
		account.RevokedAt != nil || (account.ExpireAt != nil && !now.Before(*account.ExpireAt))
	if r.ACL.DeniedProducts[r.Product] {
		// Losing a grant, protocol or membership alone cannot release a slot.
		// A user deny survives leaving the squad. Squad denies require membership.
		revoked, err := sharedTicketRelease(ctx, tx, policy, product, user)
		if err != nil {
			return err
		}
		if revoked || ended || sharedProductDenied(policy, product, user, memberships, now) {
			return nil
		}
		return exitrights.ErrNoAccess
	}
	if account.Status != "active" || ended || !slices.Contains(account.EnabledProtocols, r.Protocol) ||
		!slices.Contains(memberships, squad) {
		return exitrights.ErrNoAccess
	}
	if recovery != nil {
		if err := recovery.checkGrant(policy, user, squad, now); err != nil {
			return err
		}
	}
	// A withdrawn shared ticket is a permanent block on ordinary delivery.
	// Only capacity reservation can ignore that tombstone, and it still
	// needs an independent current grant and an acknowledged withdrawal.
	released, err := sharedTicketRelease(ctx, tx, policy, product, user)
	if err != nil {
		return err
	}
	if released {
		policy.Assignments = slices.DeleteFunc(policy.Assignments, func(a productaccess.Assignment) bool {
			return a.Revoked && a.ProductID == product && a.UserID == user && productaccess.IsSharedTicket(a.LeaseID)
		})
	}
	return verifySharedBinding(ctx, tx, policy, product, user, squad, memberships, now)
}

func sharedProductDenied(policy *productaccess.Policy, product, user uuid.UUID, memberships []uuid.UUID, now time.Time) bool {
	return slices.ContainsFunc(policy.Assignments, func(a productaccess.Assignment) bool {
		return a.ProductID == product && a.Denied && !a.Revoked && a.LeaseID == uuid.Nil && a.LeaseVersion == 0 &&
			(a.ExpiresAt.IsZero() || now.Before(a.ExpiresAt)) &&
			(a.UserID == user || (a.SquadID != uuid.Nil && slices.Contains(memberships, a.SquadID)))
	})
}

func verifySharedBinding(ctx context.Context, tx pgx.Tx, policy *productaccess.Policy, product, user, squad uuid.UUID, memberships []uuid.UUID, now time.Time) error {
	groups, err := squads.NewReader(tx).UserSnapshotSquads(ctx, user)
	if err != nil {
		return fmt.Errorf("read shared squad grants: %w", err)
	}
	i := slices.IndexFunc(groups, func(g subscribers.SquadRecord) bool { return g.ID == squad.String() })
	if i < 0 || groups[i].HostGrant == nil {
		return exitrights.ErrNoAccess
	}
	grant := groups[i].HostGrant
	hosts := make([]uuid.UUID, 0, len(grant.HostIDs))
	for _, raw := range grant.HostIDs {
		id, ok := sharedAuthorityUUID(raw)
		if !ok {
			return exitrights.ErrNoAccess
		}
		hosts = append(hosts, id)
	}
	for _, b := range policy.Bindings {
		if !b.Active || b.ProductID != product || !slices.Contains(grant.ProfileIDs, b.ProfileID.String()) ||
			!policy.AllowedFor(user, b.BindingID, b.NodeID, b.ProfileID, memberships, []uuid.UUID{squad}, now) {
			continue
		}
		ok, err := productaccess.LockSharedDirect(ctx, tx, b.BindingID, b.NodeID, b.ProfileID, hosts)
		if err != nil {
			return fmt.Errorf("lock shared direct binding: %w", err)
		}
		if ok {
			return nil
		}
	}
	return exitrights.ErrNoAccess
}
