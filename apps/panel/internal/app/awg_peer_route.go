package app

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// AWGPeerRoute is desired state from a trusted control plane. No address,
// policy selector or previous acknowledgement comes from the end user.
type AWGPeerRoute struct {
	Peer                                               awgdevices.PeerRef
	ProductID, LeaseID                                 uuid.UUID
	LeaseVersion, GrantVersion, PairVersion            int64
	PairID, AttemptID                                  uuid.UUID
	Revision                                           string
	Entry, Exit                                        wire.NativeGREEnd
	Key                                                uint32
	MTU                                                int
	IssuedAt, ValidUntil                               time.Time
	EntryTable, EntryPriority, ExitTable, ExitPriority uint32
}

// Compare persisted instants independently of their display zone or
// monotonic readings carried by a value produced in this process.
func (route AWGPeerRoute) canonical() AWGPeerRoute {
	route.IssuedAt = route.IssuedAt.UTC()
	route.ValidUntil = route.ValidUntil.UTC()
	return route
}

// AWGPeerAuthority must resolve the current permitted assignment from the
// device identity, independently of any supplied plan, on every call.
type AWGPeerAuthority func(context.Context, awgdevices.Identity) (AWGPeerRoute, error)

type AWGPeerRouter struct {
	pool, journal *pgxpool.Pool
	agent         nativegre.InventoryTransport
	current       AWGPeerAuthority
}

// NewAWGPeerRouter is shared by workers for the lifetime of the service.
// Advisory locks need dedicated sessions across RPCs. Never wait for an
// authorization read from a pool whose last connection is held by our lock.
func NewAWGPeerRouter(ctx context.Context, pool *pgxpool.Pool, agent nativegre.InventoryTransport, current AWGPeerAuthority) (*AWGPeerRouter, error) {
	if pool == nil || agent == nil || current == nil {
		return nil, wire.ErrNativeGREInvalid
	}
	cfg := pool.Config()
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	cfg.MaxConns = min(cfg.MaxConns, 4)
	journal, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("initialize AWG route journal: %w", err)
	}
	return &AWGPeerRouter{pool: pool, journal: journal, agent: agent, current: current}, nil
}

// Close only releases the journal sessions owned by this router.
func (r *AWGPeerRouter) Close() { r.journal.Close() }

// One independently revocable link per device. Binding, delivery revisions
// and selected exit are deliberately not part of its durable high-water mark.
func peerLink(id awgdevices.Identity) (uuid.UUID, error) {
	if id.DeviceID == uuid.Nil || id.OwnerID == uuid.Nil || id.ProfileID == uuid.Nil {
		return uuid.Nil, awgdevices.ErrInvalid
	}
	return uuid.NewSHA1(id.DeviceID, []byte("iceslab/awg-peer/v1/"+id.OwnerID.String()+"/"+id.ProfileID.String())), nil
}

// Apply selects a single /32 and a single approved exit address. A change of
// address on the same pair withdraws both ends before opening the new route.
// A different physical pair needs an explicit migration, never a hidden fallback.
func (r AWGPeerRouter) Apply(ctx context.Context, want AWGPeerRoute, previous nativegre.Result) (nativegre.Result, error) {
	if r.journal == nil || r.pool == nil || r.agent == nil || r.current == nil || want.Entry.NodeID != want.Peer.NodeID ||
		want.AttemptID == uuid.Nil || want.PairID == uuid.Nil {
		return nativegre.Result{}, wire.ErrNativeGREInvalid
	}
	want = want.canonical()
	link, err := peerLink(want.Peer.Identity)
	if err != nil {
		return nativegre.Result{}, err
	}
	ctx, cancel := context.WithDeadline(ctx, want.ValidUntil)
	defer cancel()
	policy, err := r.policy(ctx, want)
	// A previously confirmed peer may be in a changing roster. Carry that
	// observation only to validate an existing replay. Admission still
	// rejects all new attempts, even if the roster settles under the lock.
	obsolete := errors.Is(err, awgdevices.ErrPeerRevision)
	if err != nil && !obsolete {
		return nativegre.Result{}, err
	}
	plan := wire.NativeGREPlan{
		LinkID: link, PairID: want.PairID, AttemptID: want.AttemptID, Revision: want.Revision,
		Entry: want.Entry, Exit: want.Exit, Key: want.Key, MTU: want.MTU,
		IssuedAt: want.IssuedAt, ValidUntil: want.ValidUntil,
		Policies: []wire.NativeGREPolicy{policy},
	}
	var window nativegre.InventoryWindow
	inspect := func(ctx context.Context, candidate wire.NativeGREPlan) (nativegre.Admission, error) {
		current, err := r.current(ctx, want.Peer.Identity)
		if err != nil {
			return nativegre.Admission{}, err
		}
		current = current.canonical()
		fresh := want
		fresh.Peer.DeliveryRevision = current.Peer.DeliveryRevision
		if fresh != current || current.Peer.DeliveryRevision < want.Peer.DeliveryRevision {
			return nativegre.Admission{}, nativegre.ErrStaleRevision
		}
		admission, err := window.Inspect(ctx, r.agent, current.directedPair(), candidate, time.Now)
		if err != nil {
			return nativegre.Admission{}, fmt.Errorf("check native GRE endpoints: %w", err)
		}
		got, err := r.policy(ctx, current)
		if err != nil && !errors.Is(err, awgdevices.ErrPeerRevision) {
			return nativegre.Admission{}, err
		}
		if got != policy {
			return nativegre.Admission{}, exitrights.ErrIPMismatch
		}
		if obsolete || err != nil || current != want {
			return admission, nativegre.ErrSupersededRequest
		}
		return admission, nil
	}
	binding := nativegre.AWGBinding{
		Revision: want.Revision, OwnerID: want.Peer.OwnerID, DeviceID: want.Peer.DeviceID,
		ProfileID: want.Peer.ProfileID, BindingID: want.Peer.BindingID,
		DeviceRevision: want.Peer.DeviceRevision, DeliveryRevision: want.Peer.DeliveryRevision,
		ProductID: want.ProductID, LeaseID: want.LeaseID, LeaseVersion: want.LeaseVersion, GrantVersion: want.GrantVersion, PairVersion: want.PairVersion,
	}
	c := nativegre.New(nativegre.NewAWGStore(r.journal, binding), r.agent, inspect, time.Now)
	result, err := c.ApplyAfter(ctx, plan, previous)
	if err != nil {
		return nativegre.Result{}, fmt.Errorf("apply AWG peer route: %w", err)
	}
	return result, nil
}

// Withdraw remains available after entitlement loss, identity unlink or
// inventory failure. Only the named device and exact revision are targeted.
func (r AWGPeerRouter) Withdraw(ctx context.Context, id awgdevices.Identity, revision string) error {
	link, err := peerLink(id)
	if err != nil || r.journal == nil || r.agent == nil {
		return wire.ErrNativeGREInvalid
	}
	c := nativegre.New(nativegre.NewPostgresStore(r.journal), r.agent, nil, time.Now)
	if err := c.Revoke(ctx, link, revision); err != nil {
		return fmt.Errorf("withdraw AWG peer route: %w", err)
	}
	return nil
}

// Never hold a database transaction across an agent call. The same snapshot
// must contain the entry receipt, exit lease and complete inventory.
func (r AWGPeerRouter) policy(ctx context.Context, w AWGPeerRoute) (wire.NativeGREPolicy, error) {
	var policy wire.NativeGREPolicy
	var transitioning bool
	now := time.Now().UTC()
	if now.Before(w.IssuedAt) || !now.Before(w.ValidUntil) || w.ValidUntil.Sub(w.IssuedAt) > wire.NativeGRELifetime {
		return policy, wire.ErrNativeGREInvalid
	}
	ctx, cancel := context.WithDeadline(ctx, w.ValidUntil)
	defer cancel()
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := resolveAWGPolicy(ctx, tx, w, now, &policy)
		transitioning = errors.Is(err, awgdevices.ErrPeerRevision)
		if transitioning {
			return nil
		}
		return err
	})
	if err != nil {
		return wire.NativeGREPolicy{}, fmt.Errorf("resolve AWG peer route: %w", err)
	}
	if transitioning {
		return policy, awgdevices.ErrPeerRevision
	}
	return policy, nil
}

func checkAWGPeerGrant(ctx context.Context, tx pgx.Tx, w AWGPeerRoute, now time.Time) error {
	g, found, err := exitrights.ReadAWGPeerGrant(ctx, tx, w.Peer.DeviceID)
	if err != nil {
		return fmt.Errorf("load AWG grant: %w", err)
	}
	// A later full roster ACK for the same device may remove a neighbor.
	// An absent device or a full withdrawal revokes its grant in the database.
	if !found || g.Revoked || g.Version != w.GrantVersion || g.OwnerID != w.Peer.OwnerID || g.ProfileID != w.Peer.ProfileID ||
		g.BindingID != w.Peer.BindingID || g.EntryNodeID != w.Peer.NodeID || g.EntryNodeID != w.Entry.NodeID || g.ExitNodeID != w.Exit.NodeID ||
		g.ProductID != w.ProductID || g.LeaseID != w.LeaseID || g.LeaseVersion != w.LeaseVersion ||
		g.DeviceRevision != w.Peer.DeviceRevision || g.DeliveryRevision > w.Peer.DeliveryRevision {
		return exitrights.ErrNoAccess
	}
	denied, err := productaccess.AWGProductDenied(ctx, tx, g.ProductID, g.OwnerID, now)
	if err != nil {
		return fmt.Errorf("check AWG product denial: %w", err)
	}
	if denied {
		return exitrights.ErrNoAccess
	}
	return nil
}

func (w AWGPeerRoute) directedPair() wire.NativeGREPair {
	return wire.NativeGREPair{ID: w.PairID, Approved: true, Entry: w.Entry.NativeGREPairSide, Exit: w.Exit.NativeGREPairSide}
}

func resolveAWGPolicy(ctx context.Context, tx pgx.Tx, w AWGPeerRoute, now time.Time, policy *wire.NativeGREPolicy) error {
	if err := nativegre.CheckPairApproval(ctx, tx, w.directedPair(), w.PairVersion); err != nil {
		return fmt.Errorf("check directed native GRE pair: %w", err)
	}
	return resolveAWGSourcePolicy(ctx, tx, w, now, policy)
}

// Device assignment may precede pair approval. Only resolveAWGPolicy can
// authorize installation, replay or retention of a route.
func resolveAWGSourcePolicy(ctx context.Context, tx pgx.Tx, w AWGPeerRoute, now time.Time, policy *wire.NativeGREPolicy) error {
	if err := checkAWGPeerGrant(ctx, tx, w, now); err != nil {
		return err
	}
	peer, err := awgdevices.CheckPeerContinuityUntil(ctx, tx, w.Peer, w.ValidUntil)
	transitioning := errors.Is(err, awgdevices.ErrPeerRevision)
	if err != nil && !transitioning {
		return fmt.Errorf("check AWG receipt: %w", err)
	}
	inventory := addressinventory.New(tx)
	snapshot, err := inventory.VerifiedSnapshot(ctx, w.Exit.NodeID, now)
	if err != nil {
		return fmt.Errorf("verify exit inventory: %w", err)
	}
	source, err := exitrights.ResolveAWGSource(ctx, tx, w.LeaseID, w.LeaseVersion, w.ProductID, w.Peer.OwnerID, w.Exit.NodeID, snapshot, now)
	if err != nil {
		return fmt.Errorf("resolve AWG lease: %w", err)
	}
	stored, ok, err := inventory.Read(ctx, w.Exit.NodeID, now)
	if err != nil {
		return fmt.Errorf("read exit inventory: %w", err)
	}
	if !ok || !personalInventoryMatches(stored, snapshot, source) {
		return addressinventory.ErrInventoryChanged
	}
	observed, err := time.Parse(time.RFC3339Nano, snapshot.ObservedAt)
	if err != nil || w.ValidUntil.After(source.ExpiresAt) || w.ValidUntil.After(observed.Add(addressinventory.MaxAge)) {
		return exitrights.ErrUnconfirmed
	}
	local, err := netip.ParseAddr(source.LocalIP)
	if err != nil || !local.Is4() || !peer.Is4() {
		return exitrights.ErrIPMismatch
	}
	*policy = wire.NativeGREPolicy{Source: netip.PrefixFrom(peer, 32), SNAT: local,
		EntryTable: w.EntryTable, EntryPriority: w.EntryPriority, ExitTable: w.ExitTable, ExitPriority: w.ExitPriority}
	if transitioning {
		return awgdevices.ErrPeerRevision
	}
	return nil
}

// An existing unchanged device may survive a roster reduction. This check
// never authorizes a new route, refreshes an expiry or publishes a receipt.
func keepAWGPeer(ctx context.Context, tx pgx.Tx, plan wire.NativeGREPlan, b nativegre.AWGBinding) bool {
	id := awgdevices.Identity{DeviceID: b.DeviceID, OwnerID: b.OwnerID, ProfileID: b.ProfileID}
	link, err := peerLink(id)
	if err != nil || link != plan.LinkID || len(plan.Policies) != 1 || b.Revision != plan.Revision {
		return false
	}
	rule := plan.Policies[0]
	want := AWGPeerRoute{
		Peer: awgdevices.PeerRef{Identity: id, Target: awgdevices.Target{NodeID: plan.Entry.NodeID, BindingID: b.BindingID},
			DeviceRevision: b.DeviceRevision, DeliveryRevision: b.DeliveryRevision},
		ProductID: b.ProductID, LeaseID: b.LeaseID, LeaseVersion: b.LeaseVersion,
		Entry: plan.Entry, GrantVersion: b.GrantVersion, PairID: plan.PairID, PairVersion: b.PairVersion, Exit: plan.Exit, ValidUntil: plan.ValidUntil, EntryTable: rule.EntryTable, EntryPriority: rule.EntryPriority,
		ExitTable: rule.ExitTable, ExitPriority: rule.ExitPriority,
	}
	now := time.Now().UTC()
	if now.Before(plan.IssuedAt) || !now.Before(plan.ValidUntil) || plan.ValidUntil.Sub(plan.IssuedAt) > wire.NativeGRELifetime {
		return false
	}
	var got wire.NativeGREPolicy
	err = resolveAWGPolicy(ctx, tx, want, now, &got)
	return (err == nil || errors.Is(err, awgdevices.ErrPeerRevision)) && got == rule
}
