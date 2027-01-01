// Package productaccess stores the operator's product-to-binding policy.
package productaccess

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/sqlcgen"
)

var (
	ErrConflict = errors.New("product access version or owner conflict")
	ErrInvalid  = errors.New("invalid product access record")
	ErrNotFound = errors.New("product access record not found")
)

// DBTX is the sqlc/pgx transaction-compatible read boundary.
type DBTX = sqlcgen.DBTX

// Binding identifies one existing direct Xray binding without making product
// policy depend on the node's current hardware.
type Binding struct {
	ProductID uuid.UUID
	BindingID uuid.UUID
	NodeID    uuid.UUID
	ProfileID uuid.UUID
	Version   int64
	Active    bool
}

// Assignment narrows an already permitted product for one user or squad.
// Revoked is terminal; a new assignment ID is required after revocation.
type Assignment struct {
	ID           uuid.UUID
	ProductID    uuid.UUID
	UserID       uuid.UUID
	SquadID      uuid.UUID
	Version      int64
	Denied       bool
	Revoked      bool
	LeaseID      uuid.UUID
	LeaseVersion int64
	ExpiresAt    time.Time

	// Snapshot-only evidence. The lease stays intact so a reader unaware of
	// these fields still refuses the private assignment.
	PersonalBindingID uuid.UUID `json:",omitzero"`
	PersonalUntil     int64     `json:",omitzero"` // Unix milliseconds
}

// Policy is an immutable read snapshot. Bindings include inactive tombstones
// so a retired binding remains managed and cannot fall back to legacy access.
type Policy struct {
	Bindings    []Binding
	Assignments []Assignment

	productVersions map[uuid.UUID]int64
}

// Managed reports whether a binding ID belongs to product policy, including an
// inactive tombstone.
func (p *Policy) Managed(binding uuid.UUID) bool {
	for _, item := range p.Bindings {
		if item.BindingID == binding {
			return true
		}
	}
	return false
}

// ProductVersion returns the current CAS version, or zero when the product is
// absent. A loaded empty product still has its version in the private catalog.
func (p *Policy) ProductVersion(productID uuid.UUID) int64 {
	if p.productVersions != nil {
		return p.productVersions[productID]
	}
	var version int64
	for _, binding := range p.Bindings {
		if binding.ProductID == productID && binding.Version > version {
			version = binding.Version
		}
	}
	return version
}

// Allowed checks the exact binding/node/profile and applies current user or
// squad assignments. Deny wins, expired assignments are ignored, and an
// unmanaged binding remains legacy-compatible.
func (p *Policy) Allowed(user, binding, node, profile uuid.UUID, squads []uuid.UUID, now time.Time) bool {
	return p.AllowedFor(user, binding, node, profile, squads, squads, now)
}

// AllowedFor uses granting squads only when they are also current memberships.
// Denials are considered for every current membership, so a denied squad cannot
// be bypassed by another granting squad.
func (p *Policy) AllowedFor(user, binding, node, profile uuid.UUID, memberships, granting []uuid.UUID, now time.Time) bool {
	var selected *Binding
	for i := range p.Bindings {
		item := &p.Bindings[i]
		if item.BindingID != binding {
			continue
		}
		if selected != nil {
			return false
		}
		selected = item
	}
	if selected == nil {
		return true
	}
	if !selected.Active || selected.NodeID != node || selected.ProfileID != profile {
		return false
	}
	membershipSet := make(map[uuid.UUID]struct{}, len(memberships))
	for _, squad := range memberships {
		membershipSet[squad] = struct{}{}
	}
	grantingSet := make(map[uuid.UUID]struct{}, len(granting))
	for _, squad := range granting {
		if _, ok := membershipSet[squad]; ok {
			grantingSet[squad] = struct{}{}
		}
	}
	denied, allowed, stalePrivate := false, false, false
	for _, assignment := range p.Assignments {
		if assignment.ProductID != selected.ProductID {
			continue
		}
		userMatch := assignment.UserID != uuid.Nil && assignment.UserID == user
		leased := assignment.LeaseID != uuid.Nil || assignment.LeaseVersion != 0
		if assignment.Revoked {
			// A personal lease tombstone must still prevent fallback to a shared grant.
			if userMatch && assignment.SquadID == uuid.Nil && leased {
				return false
			}
			continue
		}

		membershipMatch := false
		grantingMatch := false
		if assignment.SquadID != uuid.Nil {
			_, membershipMatch = membershipSet[assignment.SquadID]
			_, grantingMatch = grantingSet[assignment.SquadID]
		}
		if !assignment.ExpiresAt.IsZero() && !now.Before(assignment.ExpiresAt) {
			if leased {
				stalePrivate = stalePrivate || userMatch || membershipMatch
			}
			continue
		}
		if leased && (userMatch || membershipMatch) {
			denied = true
		}
		if assignment.Denied && (userMatch || membershipMatch) {
			denied = true
		}
		if !assignment.Denied && (userMatch || grantingMatch) {
			allowed = true
		}
	}
	if len(grantingSet) == 0 {
		return false
	}
	return allowed && !denied && !stalePrivate
}

// AWGProductDenied checks active explicit denials for the user and their current
// squads. The caller must independently verify the AWG grant and lease.
func AWGProductDenied(ctx context.Context, tx pgx.Tx, product, user uuid.UUID, now time.Time) (bool, error) {
	if tx == nil || product == uuid.Nil || user == uuid.Nil || now.IsZero() {
		return true, ErrInvalid
	}
	denied, err := sqlcgen.New(tx).AWGProductDenied(ctx, sqlcgen.AWGProductDeniedParams{
		ProductID: product, UserID: user, AtTime: now,
	})
	if err != nil {
		return true, fmt.Errorf("read AWG product denial: %w", err)
	}
	return denied, nil
}

// Load reads only the private product-access catalog and returns a snapshot.
func Load(ctx context.Context, db DBTX) (*Policy, error) {
	queries := sqlcgen.New(db)
	productRows, err := queries.ListProducts(ctx)
	if err != nil {
		return nil, fmt.Errorf("load product access products: %w", err)
	}
	bindingRows, err := queries.ListBindings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load product access bindings: %w", err)
	}
	assignmentRows, err := queries.ListAssignments(ctx)
	if err != nil {
		return nil, fmt.Errorf("load product access assignments: %w", err)
	}
	bindingIDs := make([]uuid.UUID, 0, len(bindingRows))
	for _, row := range bindingRows {
		bindingIDs = append(bindingIDs, row.BindingID)
	}
	validRows, err := queries.CurrentDirectXrayBindings(ctx, bindingIDs)
	if err != nil {
		return nil, fmt.Errorf("validate current product access bindings: %w", err)
	}
	validBindings := make(map[uuid.UUID]struct{}, len(validRows))
	for _, row := range validRows {
		validBindings[row] = struct{}{}
	}
	policy := &Policy{
		Bindings:        make([]Binding, 0, len(bindingRows)),
		Assignments:     make([]Assignment, 0, len(assignmentRows)),
		productVersions: make(map[uuid.UUID]int64, len(productRows)),
	}
	for _, row := range productRows {
		if row.ProductID == uuid.Nil || row.Version <= 0 {
			return nil, ErrInvalid
		}
		policy.productVersions[row.ProductID] = row.Version
	}
	for _, row := range bindingRows {
		if row.BindingID == uuid.Nil || row.ProductID == uuid.Nil || row.NodeID == uuid.Nil || row.ProfileID == uuid.Nil || row.Version <= 0 {
			return nil, ErrInvalid
		}
		if _, ok := policy.productVersions[row.ProductID]; !ok {
			return nil, ErrInvalid
		}
		_, current := validBindings[row.BindingID]
		policy.Bindings = append(policy.Bindings, Binding{BindingID: row.BindingID, ProductID: row.ProductID, NodeID: row.NodeID, ProfileID: row.ProfileID, Version: row.Version, Active: row.Active && current})
	}
	for _, row := range assignmentRows {
		userID, squadID := uuidOrNil(row.UserID), uuidOrNil(row.SquadID)
		if row.ID == uuid.Nil || row.ProductID == uuid.Nil || (userID == uuid.Nil && squadID == uuid.Nil) || row.Version <= 0 {
			return nil, ErrInvalid
		}
		if _, ok := policy.productVersions[row.ProductID]; !ok {
			return nil, ErrInvalid
		}
		policy.Assignments = append(policy.Assignments, Assignment{ID: row.ID, ProductID: row.ProductID, UserID: userID, SquadID: squadID, Version: row.Version, Denied: row.Denied, Revoked: row.Revoked, LeaseID: row.LeaseID, LeaseVersion: row.LeaseVersion, ExpiresAt: row.ExpiresAt})
	}
	return policy, nil
}

// Lock takes the single transaction advisory lock required before an operator
// performs Load followed by WriteProduct or WriteAssignment.
func Lock(ctx context.Context, tx pgx.Tx) error {
	if err := sqlcgen.New(tx).LockProductAccess(ctx); err != nil {
		return fmt.Errorf("lock product access policy: %w", err)
	}
	return nil
}

// TryLock avoids a lock cycle for callers that already own a pool row.
func TryLock(ctx context.Context, tx pgx.Tx) (bool, error) {
	ok, err := sqlcgen.New(tx).TryLockProductAccess(ctx)
	if err != nil {
		return false, fmt.Errorf("try product access policy lock: %w", err)
	}
	return ok, nil
}

// LockSharedDirect locks the active binding, profile, live node and one enabled
// host until tx ends. An empty host grant allows any enabled host.
func LockSharedDirect(ctx context.Context, tx pgx.Tx, binding, node, profile uuid.UUID, allowedHosts []uuid.UUID) (bool, error) {
	if binding == uuid.Nil || node == uuid.Nil || profile == uuid.Nil {
		return false, nil
	}
	_, err := sqlcgen.New(tx).LockSharedDirect(ctx, sqlcgen.LockSharedDirectParams{
		BindingID: binding, NodeID: node, ProfileID: profile, AllowedHosts: allowedHosts,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock shared direct binding: %w", err)
	}
	// LockCascadeNodes takes FOR NO KEY UPDATE. If we waited on it,
	// NOT EXISTS above used the snapshot from before that writer committed.
	// Read Committed gives this second statement a fresh snapshot while
	// our node lock now blocks the next topology change.
	ids, err := sqlcgen.New(tx).CurrentDirectXrayBindings(ctx, []uuid.UUID{binding})
	if err != nil {
		return false, fmt.Errorf("recheck shared cascade entry: %w", err)
	}
	return len(ids) == 1 && ids[0] == binding, nil
}

// ResolveBindings validates that IDs are enabled, direct Xray bindings. The
// public catalog has no cascade foreign key for a binding; cascade references
// are therefore not accepted as a substitute for this direct catalog lookup.
func ResolveBindings(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) ([]Binding, error) {
	if len(ids) == 0 {
		return []Binding{}, nil
	}
	seen := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			return nil, ErrInvalid
		}
		seen[id] = struct{}{}
	}
	rows, err := sqlcgen.New(tx).ResolveDirectXrayBindings(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("resolve direct Xray bindings: %w", err)
	}
	if len(rows) != len(seen) {
		return nil, ErrNotFound
	}
	out := make([]Binding, 0, len(rows))
	for _, row := range rows {
		out = append(out, Binding{BindingID: row.BindingID, NodeID: row.NodeID, ProfileID: row.ProfileID, Active: true})
	}
	return out, nil
}

// ValidateTarget checks the product and the live user/squad catalog before an
// assignment is written. It does not accept operator-supplied display fields.
func ValidateTarget(ctx context.Context, tx pgx.Tx, assignment Assignment) error {
	if assignment.ProductID == uuid.Nil || (assignment.UserID == uuid.Nil) == (assignment.SquadID == uuid.Nil) {
		return ErrInvalid
	}
	row, err := sqlcgen.New(tx).ResolveProductTarget(ctx, sqlcgen.ResolveProductTargetParams{ProductID: assignment.ProductID, UserID: assignment.UserID, SquadID: assignment.SquadID})
	if err != nil {
		return fmt.Errorf("validate product access target: %w", err)
	}
	if !row.ProductExists || (assignment.UserID != uuid.Nil && !row.UserExists) || (assignment.SquadID != uuid.Nil && !row.SquadExists) {
		return ErrNotFound
	}
	return nil
}

// AffectedUsers returns current and previously affected users for a binding
// node change, direct user target, or squad membership change.
func AffectedUsers(ctx context.Context, tx pgx.Tx, nodeIDs, userIDs, squadIDs []uuid.UUID) ([]uuid.UUID, error) {
	rows, err := sqlcgen.New(tx).AffectedProductAccessUsers(ctx, sqlcgen.AffectedProductAccessUsersParams{NodeIds: nodeIDs, UserIds: userIDs, SquadIds: squadIDs})
	if err != nil {
		return nil, fmt.Errorf("find affected product access users: %w", err)
	}
	out := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if row != nil {
			out = append(out, *row)
		}
	}
	return out, nil
}

// WriteProduct replaces one product's binding set under an optimistic CAS.
// Removed bindings remain inactive tombstones; assignments are untouched.
func WriteProduct(ctx context.Context, tx pgx.Tx, productID uuid.UUID, expected int64, bindings []Binding) (int64, error) {
	if productID == uuid.Nil || expected < 0 {
		return 0, ErrInvalid
	}
	seen := make(map[uuid.UUID]struct{}, len(bindings))
	for _, binding := range bindings {
		if binding.ProductID != productID || binding.BindingID == uuid.Nil || binding.NodeID == uuid.Nil || binding.ProfileID == uuid.Nil || binding.Version < 0 {
			return 0, ErrInvalid
		}
		if _, ok := seen[binding.BindingID]; ok {
			return 0, ErrInvalid
		}
		seen[binding.BindingID] = struct{}{}
	}
	queries := sqlcgen.New(tx)
	currentBindings := make(map[uuid.UUID]sqlcgen.GetBindingRow, len(bindings))
	for _, binding := range bindings {
		current, getErr := queries.GetBinding(ctx, binding.BindingID)
		if errors.Is(getErr, pgx.ErrNoRows) {
			continue
		}
		if getErr != nil {
			return 0, fmt.Errorf("lock product access binding: %w", getErr)
		}
		currentBindings[binding.BindingID] = current
	}
	row, err := queries.GetProduct(ctx, productID)
	created := false
	if errors.Is(err, pgx.ErrNoRows) {
		if expected != 0 || len(bindings) == 0 {
			if expected != 0 {
				return 0, ErrNotFound
			}
			return 0, ErrInvalid
		}
		if err := queries.InsertProduct(ctx, sqlcgen.InsertProductParams{ProductID: productID, Version: 1}); err != nil {
			if isUniqueViolation(err) {
				return 0, ErrConflict
			}
			return 0, fmt.Errorf("insert product access product: %w", err)
		}
		row.Version = 1
		created = true
	} else if err != nil {
		return 0, fmt.Errorf("lock product access product: %w", err)
	} else if row.Version != expected {
		return 0, ErrConflict
	}
	newVersion := row.Version
	if !created {
		newVersion++
		affected, updateErr := queries.UpdateProduct(ctx, sqlcgen.UpdateProductParams{ProductID: productID, Version: newVersion, Version_2: row.Version})
		if updateErr != nil {
			return 0, fmt.Errorf("update product access product: %w", updateErr)
		}
		if affected != 1 {
			return 0, ErrConflict
		}
	}
	if err := queries.RetireProductBindings(ctx, sqlcgen.RetireProductBindingsParams{ProductID: productID, Version: newVersion}); err != nil {
		return 0, fmt.Errorf("retire product access bindings: %w", err)
	}
	for _, binding := range bindings {
		current, exists := currentBindings[binding.BindingID]
		if !exists {
			version := newVersion
			if err := queries.InsertBinding(ctx, sqlcgen.InsertBindingParams{BindingID: binding.BindingID, ProductID: productID, NodeID: binding.NodeID, ProfileID: binding.ProfileID, Version: version, Active: binding.Active}); err != nil {
				if isUniqueViolation(err) {
					return 0, ErrConflict
				}
				return 0, fmt.Errorf("insert product access binding: %w", err)
			}
			continue
		}
		if current.ProductID != productID {
			return 0, ErrConflict
		}
		if !current.Active {
			return 0, ErrConflict
		}
		if current.NodeID != binding.NodeID || current.ProfileID != binding.ProfileID {
			return 0, ErrConflict
		}
		version := newVersion
		affected, updateErr := queries.UpdateBinding(ctx, sqlcgen.UpdateBindingParams{BindingID: binding.BindingID, NodeID: binding.NodeID, ProfileID: binding.ProfileID, Version: version, Active: binding.Active, ProductID: productID})
		if updateErr != nil {
			return 0, fmt.Errorf("update product access binding: %w", updateErr)
		}
		if affected != 1 {
			return 0, ErrConflict
		}
	}
	return newVersion, nil
}

// WriteAssignment writes one user/squad narrowing record with CAS. Owner and
// product identity cannot change, and a revoked record cannot be reopened.
func WriteAssignment(ctx context.Context, tx pgx.Tx, assignment Assignment, expected int64) (int64, error) {
	if assignment.ID == uuid.Nil || assignment.ProductID == uuid.Nil || (assignment.UserID == uuid.Nil) == (assignment.SquadID == uuid.Nil) || expected < 0 || assignment.LeaseVersion < 0 {
		return 0, ErrInvalid
	}
	if (assignment.LeaseID == uuid.Nil) != (assignment.LeaseVersion == 0) {
		return 0, ErrInvalid
	}
	if err := ValidateTarget(ctx, tx, assignment); err != nil {
		return 0, err
	}
	queries := sqlcgen.New(tx)
	current, err := queries.GetAssignment(ctx, assignment.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		if expected != 0 {
			return 0, ErrConflict
		}
		if err := queries.InsertAssignment(ctx, sqlcgen.InsertAssignmentParams{ID: assignment.ID, ProductID: assignment.ProductID, Column3: assignment.UserID, Column4: assignment.SquadID, Version: 1, Denied: assignment.Denied, Revoked: assignment.Revoked, LeaseID: assignment.LeaseID, LeaseVersion: assignment.LeaseVersion, ExpiresAt: assignment.ExpiresAt}); err != nil {
			if isUniqueViolation(err) {
				return 0, ErrConflict
			}
			return 0, fmt.Errorf("insert product access assignment: %w", err)
		}
		return 1, nil
	}
	if err != nil {
		return 0, fmt.Errorf("lock product access assignment: %w", err)
	}
	if current.ProductID != assignment.ProductID || uuidOrNil(current.UserID) != assignment.UserID || uuidOrNil(current.SquadID) != assignment.SquadID || current.Revoked || current.Version != expected {
		return 0, ErrConflict
	}
	next := current.Version + 1
	affected, err := queries.UpdateAssignment(ctx, sqlcgen.UpdateAssignmentParams{ID: assignment.ID, Version: next, Denied: assignment.Denied, Revoked: assignment.Revoked, LeaseID: assignment.LeaseID, LeaseVersion: assignment.LeaseVersion, ExpiresAt: assignment.ExpiresAt, Version_2: current.Version, ProductID: assignment.ProductID, Column10: assignment.UserID, Column11: assignment.SquadID})
	if err != nil {
		return 0, fmt.Errorf("update product access assignment: %w", err)
	}
	if affected != 1 {
		return 0, ErrConflict
	}
	return next, nil
}

// RevokeLeasedAssignment can only close the exact existing user grant.
// Deletion of the user must not prevent withdrawal of an exclusive lease.
// The caller holds the policy lock and has already verified and transitioned
// the matching lease in this transaction. Preserve every other stored field.
func RevokeLeasedAssignment(ctx context.Context, tx pgx.Tx, prior Assignment, withdrawn int64) (int64, error) {
	if tx == nil || prior.ID == uuid.Nil || prior.ProductID == uuid.Nil || prior.UserID == uuid.Nil ||
		prior.SquadID != uuid.Nil || prior.Revoked || prior.Version < 1 || prior.LeaseID == uuid.Nil ||
		IsSharedTicket(prior.LeaseID) || prior.LeaseVersion < 1 || withdrawn <= prior.LeaseVersion {
		return 0, ErrConflict
	}
	q := sqlcgen.New(tx)
	row, err := q.GetAssignment(ctx, prior.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrConflict
	}
	if err != nil {
		return 0, fmt.Errorf("lock assignment for withdrawal: %w", err)
	}
	if row.ProductID != prior.ProductID || uuidOrNil(row.UserID) != prior.UserID || row.SquadID != nil ||
		row.Version != prior.Version || row.Revoked || row.LeaseID != prior.LeaseID || row.LeaseVersion != prior.LeaseVersion {
		return 0, ErrConflict
	}
	n, err := q.UpdateAssignment(ctx, sqlcgen.UpdateAssignmentParams{
		ID: row.ID, ProductID: row.ProductID, Column10: prior.UserID, Column11: uuid.Nil,
		Version: row.Version + 1, Version_2: row.Version, Revoked: true, Denied: row.Denied,
		LeaseID: row.LeaseID, LeaseVersion: withdrawn, ExpiresAt: row.ExpiresAt,
	})
	if err != nil {
		return 0, fmt.Errorf("withdraw assignment: %w", err)
	}
	if n != 1 {
		return 0, ErrConflict
	}
	return row.Version + 1, nil
}

func uuidOrNil(value *uuid.UUID) uuid.UUID {
	if value == nil {
		return uuid.Nil
	}
	return *value
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
