package app

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// A reservation owns capacity only. Neither the node roster nor a subscription
// can use it as an admission receipt.
type sharedReservation struct {
	sharedProductBinding
	binding   productaccess.Binding
	inventory addressinventory.Inventory
	state     exitrights.SharedState
}

func operateSharedPool(ctx context.Context, pool *pgxpool.Pool, product uuid.UUID, change *sharedPoolChange) (sharedPoolView, error) {
	r := sharedReservation{sharedProductBinding: sharedProductBinding{
		PoolID:    exitrights.SharedXrayPoolID(product),
		ProductID: product, Protocol: "xray",
	}}
	store := exitrights.NewStore(pool).WithSharedAuthorization(sharedAuthorization(r.sharedProductBinding))
	state, err := store.ReadSharedPool(ctx, r.PoolID)
	if err != nil && !errors.Is(err, exitrights.ErrUnavailable) {
		return sharedPoolView{}, fmt.Errorf("read shared reservations: %w", err)
	}
	r.state = state
	if change != nil && change.ExpectedRevision != state.Revision {
		return sharedPoolView{}, exitrights.ErrConflict
	}
	if change != nil && change.Action == "revoke" {
		// The exact old row and an authoritative denial are sufficient even
		// after the binding or its address has gone offline.
		return r.release(ctx, pool, store, change.UserID)
	}
	// A detached pool must remain visible and clearable. Never repoint
	// existing reservations to the product's replacement node.
	if change != nil && change.Action == "configure" && len(change.Candidates) == 0 {
		if len(state.Assignments) != 0 || !r.storedNode() {
			return sharedPoolView{}, exitrights.ErrUnavailable
		}
		cleared, clearErr := store.ClearSharedPool(ctx, r.PoolID, state.Revision)
		if clearErr != nil {
			return sharedPoolView{}, fmt.Errorf("clear shared reservations: %w", clearErr)
		}
		return r.view(cleared), nil
	}
	if err := r.resolve(ctx, pool); err != nil {
		if change == nil && errors.Is(err, exitrights.ErrUnavailable) && r.storedNode() {
			return r.view(state), nil
		}
		return sharedPoolView{}, err
	}
	if change == nil {
		return r.view(state), nil
	}

	store = store.WithSharedGuard(r.guard)
	switch change.Action {
	case "configure":
		state, err = r.configure(ctx, store, change)
	case "assign":
		for _, c := range state.Candidates {
			if c.Healthy && !r.current(c) {
				return sharedPoolView{}, exitrights.ErrUnconfirmed
			}
		}
		_, state, err = store.AssignSharedState(ctx, r.request(change.UserID, change.SquadID, false))
	default:
		return sharedPoolView{}, exitrights.ErrInvalidRequest
	}
	if err != nil {
		return sharedPoolView{}, fmt.Errorf("write shared reservations: %w", err)
	}
	return r.view(state), nil
}

func (r *sharedReservation) storedNode() bool {
	if len(r.state.Candidates) == 0 {
		return false
	}
	id := r.state.Candidates[0].NodeID
	node, ok := sharedAuthorityUUID(id)
	if !ok || slices.ContainsFunc(r.state.Candidates, func(c exitrights.Candidate) bool { return c.NodeID != id }) {
		return false
	}
	r.binding.NodeID = node
	r.inventory = addressinventory.Inventory{}
	return true
}

func sharedDirect(ctx context.Context, tx pgx.Tx, product uuid.UUID) (productaccess.Binding, error) {
	policy, err := productaccess.Load(ctx, tx)
	if err != nil {
		return productaccess.Binding{}, fmt.Errorf("read shared binding: %w", err)
	}
	var current productaccess.Binding
	for _, b := range policy.Bindings {
		if b.Active && b.ProductID == product {
			if current.BindingID != uuid.Nil {
				return productaccess.Binding{}, exitrights.ErrUnavailable
			}
			current = b
		}
	}
	ok, err := productaccess.LockSharedDirect(ctx, tx, current.BindingID, current.NodeID, current.ProfileID, nil)
	if err != nil {
		return productaccess.Binding{}, fmt.Errorf("check shared binding: %w", err)
	}
	if !ok {
		return productaccess.Binding{}, exitrights.ErrUnavailable
	}
	return current, nil
}

func (r *sharedReservation) resolve(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin shared preview: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	r.binding, err = sharedDirect(ctx, tx, r.ProductID)
	if err != nil {
		return err
	}
	for _, c := range r.state.Candidates {
		if c.NodeID != r.binding.NodeID.String() {
			return exitrights.ErrUnavailable
		}
	}
	r.inventory, _, err = addressinventory.New(tx).Read(ctx, r.binding.NodeID, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("read shared inventory: %w", err)
	}
	return nil
}

// The catalog was prepared outside the write transaction. Revalidate all
// mutable inputs after acquiring the pool lock, including expected-IP edits.
func (r *sharedReservation) guard(ctx context.Context, tx pgx.Tx, locked exitrights.SharedState) error {
	// A late dedicated conflict can change candidate eligibility without a
	// pool revision change. Fence the catalog used by both review and write.
	if locked.Revision != r.state.Revision || !slices.Equal(locked.Candidates, r.state.Candidates) {
		return exitrights.ErrConflict
	}
	if err := trySharedProduct(ctx, tx); err != nil {
		return err
	}
	b, err := sharedDirect(ctx, tx, r.ProductID)
	if err != nil {
		return err
	}
	if b != r.binding {
		return exitrights.ErrConflict
	}
	inv, found, err := addressinventory.ReadLocked(ctx, tx, b.NodeID)
	if err != nil {
		return fmt.Errorf("verify locked shared inventory: %w", err)
	}
	if !found || inv.Status != "ready" {
		return exitrights.ErrUnconfirmed
	}
	before := r.inventory
	if inv.Generation != before.Generation || inv.Revision != before.Revision ||
		inv.ExpectationVersion != before.ExpectationVersion || inv.NodeID != before.NodeID ||
		!slices.Equal(inv.Addresses, before.Addresses) {
		return exitrights.ErrConflict
	}
	return nil
}

func (r *sharedReservation) observed(id string) string {
	if r.inventory.Status != "ready" || r.inventory.NodeID != r.binding.NodeID.String() {
		return ""
	}
	for _, a := range r.inventory.Addresses {
		if a.ID == id && a.Up && a.State == "confirmed" {
			ip, err := netip.ParseAddr(a.PublicIP)
			if err == nil && ip.Is4() && ip.String() == a.PublicIP {
				return a.PublicIP
			}
		}
	}
	return ""
}

func (r *sharedReservation) current(c exitrights.Candidate) bool {
	return c.Confirmed && c.NodeID == r.binding.NodeID.String() && c.PublicIP != "" && c.PublicIP == r.observed(c.ID)
}

func (r *sharedReservation) request(user, squad string, revoke bool) exitrights.Request {
	product := r.ProductID.String()
	acl := exitrights.ACL{BaseProducts: map[string]bool{product: true}}
	if revoke {
		acl = exitrights.ACL{DeniedProducts: map[string]bool{product: true}}
	}
	return exitrights.Request{PoolID: r.PoolID, Product: product, Protocol: r.Protocol, UserID: user, SquadID: squad, ACL: acl}
}

func (r *sharedReservation) release(ctx context.Context, pool *pgxpool.Pool, store *exitrights.Store, user string) (sharedPoolView, error) {
	for _, row := range r.state.Assignments {
		if row.UserID != user || row.Product != r.ProductID.String() {
			continue
		}
		node, ok := sharedAuthorityUUID(row.NodeID)
		if !ok {
			return sharedPoolView{}, exitrights.ErrConflict
		}
		r.binding.NodeID = node
		// Availability affects only the display. An unavailable inventory must
		// never strand an otherwise revocable slot.
		inv, found, readErr := addressinventory.New(pool).Read(ctx, node, time.Now().UTC())
		if readErr == nil && found {
			r.inventory = inv
		}
		state, err := store.RevokeShared(ctx, r.PoolID, r.state.Revision, []exitrights.Assignment{row},
			[]exitrights.Request{r.request(user, row.SquadID, true)})
		if err != nil {
			return sharedPoolView{}, fmt.Errorf("release shared slot: %w", err)
		}
		return r.view(state), nil
	}
	return sharedPoolView{}, exitrights.ErrUnavailable
}

func (r *sharedReservation) configure(ctx context.Context, store *exitrights.Store, change *sharedPoolChange) (exitrights.SharedState, error) {
	policy := exitrights.SharedPoolPolicy{PoolID: r.PoolID,
		Defaults: exitrights.SharedLimits{Soft: change.SoftLimit, Hard: change.HardLimit}, Overrides: make(map[string]exitrights.SharedLimits)}
	catalog := make([]exitrights.Candidate, 0, len(change.Candidates))
	ids := make(map[string]string, len(change.Candidates))
	for _, input := range change.Candidates {
		id := input.AddressID
		ip := r.observed(id)
		if ip == "" {
			return exitrights.SharedState{}, exitrights.ErrUnconfirmed
		}
		if ids[id] != "" {
			return exitrights.SharedState{}, exitrights.ErrInvalidRequest
		}
		ids[id] = ip
		if input.HardLimit != 0 || input.SoftLimit != 0 {
			policy.Overrides[id] = exitrights.SharedLimits{Soft: input.SoftLimit, Hard: input.HardLimit}
		}
		catalog = append(catalog, exitrights.Candidate{ID: id, PoolID: r.PoolID, NodeID: r.binding.NodeID.String(),
			PublicIP: ip, Scope: exitrights.ScopeShared, Weight: input.Weight, Healthy: true, Confirmed: true, State: exitrights.AddressConfirmed})
	}
	// Reconfiguration preserves the exact occupied address, including for
	// users with a live shared ticket. Only a recovery can move that ticket.
	retained := &sharedRecovery{sharedReservation: *r, slots: make(map[string]exitrights.Assignment), grants: make(map[string]productaccess.Assignment)}
	requests := make([]exitrights.Request, 0, len(r.state.Assignments))
	for _, row := range r.state.Assignments {
		retained.slots[row.UserID] = row
		if ids[row.CandidateID] != row.PublicIP {
			return exitrights.SharedState{}, exitrights.ErrUnavailable
		}
		requests = append(requests, r.request(row.UserID, row.SquadID, false))
	}
	store = store.WithSharedAuthorization(sharedAuthorizationFor(r.sharedProductBinding, retained))
	updated, err := store.ConfigureSharedPool(ctx, r.PoolID, r.state.Revision, catalog, requests, policy)
	if err != nil {
		return exitrights.SharedState{}, fmt.Errorf("configure shared catalog: %w", err)
	}
	return updated, nil
}

func (r *sharedReservation) view(state exitrights.SharedState) sharedPoolView {
	v := sharedPoolView{ProductID: r.ProductID.String(), NodeID: r.binding.NodeID.String(), Revision: state.Revision,
		Candidates: make([]sharedPoolCandidateView, 0, len(state.Candidates)), Assignments: make([]sharedPoolAssignmentView, 0, len(state.Assignments))}
	loads := make(map[string]int, len(state.Candidates))
	for _, row := range state.Assignments {
		loads[row.CandidateID]++
		v.Assignments = append(v.Assignments, sharedPoolAssignmentView{UserID: row.UserID, SquadID: row.SquadID, AddressID: row.CandidateID})
	}
	for _, c := range state.Candidates {
		current := r.current(c)
		v.Candidates = append(v.Candidates, sharedPoolCandidateView{AddressID: c.ID, Weight: c.Weight, SoftLimit: c.SoftLimit,
			HardLimit: c.Capacity, Healthy: current && c.Healthy, Confirmed: current,
			DedicatedConflict: c.DedicatedConflict, Assigned: loads[c.ID]})
	}
	return v
}
