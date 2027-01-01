package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// One instance per operator request. Only the failed address's users enter
// the plan. Never take a destination, product grant or route from the client.
type sharedRecovery struct {
	sharedReservation
	change       recoveryChange
	slots        map[string]exitrights.Assignment
	grants       map[string]productaccess.Assignment
	committing   bool
	policyTx     pgx.Tx
	lockedPolicy *productaccess.Policy
}

func (r *sharedRecovery) requests() ([]exitrights.Request, error) {
	if r.inventory.Status != "ready" || r.inventory.NodeID != r.binding.NodeID.String() {
		return nil, exitrights.ErrUnavailable
	}
	for _, a := range r.inventory.Addresses {
		if a.ID == r.change.failedID && a.Up && !r.canRecoverLiveDedicatedConflict(a) {
			// A failed observer or an unexpected public IP is not evidence
			// that the device lost the address.
			return nil, exitrights.ErrConflict
		}
	}
	for _, c := range r.state.Candidates {
		if c.ID != r.change.failedID && c.Healthy && !r.current(c) {
			return nil, exitrights.ErrUnconfirmed
		}
	}
	var requests []exitrights.Request
	r.slots = make(map[string]exitrights.Assignment)
	r.grants = make(map[string]productaccess.Assignment)
	for _, a := range r.state.Assignments {
		if a.CandidateID != r.change.failedID {
			continue
		}
		if a.NodeID != r.binding.NodeID.String() || a.Product != r.ProductID.String() {
			return nil, exitrights.ErrConflict
		}
		r.slots[a.UserID] = a
		requests = append(requests, r.request(a.UserID, a.SquadID, false))
	}
	if len(requests) == 0 {
		return nil, exitrights.ErrConflict
	}
	return requests, nil
}

// A live address may be drained only for a dedicated conflict recorded by
// the store and still confirmed at the same address, node and public IP.
func (r *sharedRecovery) canRecoverLiveDedicatedConflict(a addressinventory.Address) bool {
	now := time.Now().UTC()
	observed, err := time.Parse(time.RFC3339Nano, r.inventory.ObservedAt)
	if err != nil || observed.After(now) || !observed.After(now.Add(-addressinventory.MaxAge)) || a.Kind != "host" || a.State != "confirmed" {
		return false
	}
	for _, c := range r.state.Candidates {
		if c.ID == a.ID {
			return c.DedicatedConflict && !c.Healthy && c.PublicIP == a.PublicIP && r.current(c)
		}
	}
	return false
}

// Only the recovery transaction may treat its own pinned shared source as
// a grant for another slot. Never mutate the policy used by subscriptions.
func (r *sharedRecovery) checkGrant(policy *productaccess.Policy, user, squad uuid.UUID, now time.Time) error {
	slot, ok := r.slots[user.String()]
	if !ok || slot.SquadID != squad.String() {
		return exitrights.ErrNoAccess
	}
	var active productaccess.Assignment
	for i, a := range policy.Assignments {
		if a.ProductID != r.ProductID || a.UserID != user || a.Revoked || a.LeaseID == uuid.Nil {
			continue
		}
		if !productaccess.IsSharedTicket(a.LeaseID) || a.Denied || active.ID != uuid.Nil || (!a.ExpiresAt.IsZero() && !now.Before(a.ExpiresAt)) {
			return exitrights.ErrNoAccess
		}
		previous := exitrights.SharedProof{SquadID: squad, Source: exitrights.PersonalSource{AddressID: slot.CandidateID, PublicIP: slot.PublicIP}}
		if membership.SharedTicket(a, r.binding.BindingID, r.binding.NodeID, previous, a.LeaseVersion) != a.LeaseID {
			return exitrights.ErrConflict
		}
		active = a
		policy.Assignments[i].LeaseID, policy.Assignments[i].LeaseVersion = uuid.Nil, 0
	}
	if r.committing && r.grants[user.String()] != active {
		return exitrights.ErrConflict
	}
	r.grants[user.String()] = active
	return nil
}

func (r *sharedRecovery) digest(plan exitrights.SharedPreview) (string, error) {
	data, err := json.Marshal(struct {
		Plan                              string
		Binding                           productaccess.Binding
		Generation, Revision, Expectation string
		Grants                            map[string]productaccess.Assignment
	}{plan.Digest, r.binding, r.inventory.Generation, r.inventory.Revision, r.inventory.ExpectationVersion, r.grants})
	if err != nil {
		return "", fmt.Errorf("encode recovery approval: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Rotate the active ticket in the slot transaction. The old ACK cannot
// publish the new address. The worker confirms the replacement independently.
func (r *sharedRecovery) rotate(ctx context.Context, tx pgx.Tx, moves []exitrights.SharedMove, revision int64) error {
	now := time.Now().UTC()
	for _, move := range moves {
		a := r.grants[move.Before.UserID]
		if a.ID == uuid.Nil {
			continue
		}
		if move.After.NodeID != r.binding.NodeID.String() || move.After.PublicIP != r.observed(move.After.CandidateID) {
			return exitrights.ErrConflict
		}
		squad, ok := sharedAuthorityUUID(move.After.SquadID)
		if !ok {
			return exitrights.ErrConflict
		}
		next := exitrights.SharedProof{SquadID: squad, Source: exitrights.PersonalSource{AddressID: move.After.CandidateID, PublicIP: move.After.PublicIP}}
		a.LeaseID = membership.SharedTicket(a, r.binding.BindingID, r.binding.NodeID, next, revision)
		a.LeaseVersion = revision
		v, err := productaccess.WriteAssignment(ctx, tx, a, a.Version)
		if err != nil {
			return fmt.Errorf("replace shared grant: %w", exitrights.ErrConflict)
		}
		_, proof, err := resolvePersonalCommand(ctx, tx, a.UserID, r.binding.BindingID, r.binding.NodeID, v, now)
		if err != nil || proof.AssignmentID != a.ID || proof.AssignmentVersion != v || proof.LeaseID != a.LeaseID {
			return exitrights.ErrConflict
		}
	}
	return nil
}

func recoverSharedProduct(ctx context.Context, pool *pgxpool.Pool, product uuid.UUID, c recoveryChange) (recoveryView, error) {
	r := &sharedRecovery{change: c}
	r.sharedProductBinding = sharedProductBinding{ProductID: product, Protocol: "xray", PoolID: exitrights.SharedXrayPoolID(product)}
	store := exitrights.NewStore(pool).WithSharedAuthorization(sharedAuthorizationFor(r.sharedProductBinding, r))
	state, err := store.ReadSharedPool(ctx, r.PoolID)
	if err != nil {
		return recoveryView{}, fmt.Errorf("read recovery pool: %w", err)
	}
	if c.revision != state.Revision {
		return recoveryView{}, exitrights.ErrConflict
	}
	r.state = state
	if err := r.resolve(ctx, pool); err != nil {
		return recoveryView{}, err
	}
	requests, err := r.requests()
	if err != nil {
		return recoveryView{}, err
	}
	return r.run(ctx, store, requests)
}

func recoveryResult(revision int64, digest string, moves []exitrights.SharedMove) recoveryView {
	out := recoveryView{Revision: revision, Digest: digest, Moves: make([]recoveryMoveView, 0, len(moves))}
	for _, m := range moves {
		out.Moves = append(out.Moves, recoveryMoveView{UserID: m.Before.UserID, From: m.Before.CandidateID, To: m.After.CandidateID})
	}
	return out
}

func (r *sharedRecovery) run(ctx context.Context, store *exitrights.Store, requests []exitrights.Request) (recoveryView, error) {
	// Preview and commit are separate transactions. Both recheck the
	// current binding, membership, slot revision and exact inventory.
	store = store.WithSharedGuard(r.guard)
	plan, err := store.PreviewRecoveryWithInventory(ctx, r.PoolID, r.change.failedID, r.inventory, time.Now().UTC(), requests)
	if err != nil {
		return recoveryView{}, fmt.Errorf("review lost source: %w", err)
	}
	if len(plan.Moves) == 0 || plan.Revision != r.change.revision {
		return recoveryView{}, exitrights.ErrConflict
	}
	digest, err := r.digest(plan)
	if err != nil {
		return recoveryView{}, err
	}
	if r.change.batch == 0 {
		return recoveryResult(plan.Revision, digest, plan.Moves), nil
	}
	if digest != r.change.digest {
		return recoveryView{}, exitrights.ErrConflict
	}
	r.committing = true
	batch := min(r.change.batch, len(plan.Moves))
	hook := func(ctx context.Context, tx pgx.Tx, before, after exitrights.SharedState, moves []exitrights.SharedMove) error {
		if before.Revision != plan.Revision || after.Revision <= before.Revision || !slices.Equal(moves, plan.Moves[:batch]) {
			return exitrights.ErrConflict
		}
		return r.rotate(ctx, tx, moves, after.Revision)
	}
	saved, err := store.CommitRecoveryBatchWithInventory(ctx, plan, r.inventory, time.Now().UTC(), requests, r.change.batch, 30*time.Second, hook)
	if err != nil {
		return recoveryView{}, fmt.Errorf("commit recovery: %w", err)
	}
	return recoveryResult(saved.Revision, digest, plan.Moves[:batch]), nil
}
