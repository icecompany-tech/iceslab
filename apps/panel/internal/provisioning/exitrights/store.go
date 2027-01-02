package exitrights

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

// ReadDedicatedPreview requires one repeatable-read snapshot for the
// inventory, NAT collisions, lease catalog and both routing journals.
func ReadDedicatedPreview(ctx context.Context, tx pgx.Tx, node uuid.UUID, now time.Time) (DedicatedPreview, bool, error) {
	inv, found, err := addressinventory.New(tx).Read(ctx, node, now)
	if err != nil {
		return DedicatedPreview{}, false, fmt.Errorf("read dedicated inventory: %w", err)
	}
	if !found {
		return DedicatedPreview{}, false, nil
	}
	preview, err := dedicatedConflicts(ctx, tx, node, inv)
	return preview, err == nil, err
}

func dedicatedConflicts(ctx context.Context, tx pgx.Tx, node uuid.UUID, inv addressinventory.Inventory) (DedicatedPreview, error) {
	ips := confirmedDedicatedIPs(inv)
	conflicts, err := sqlcgen.New(tx).ReadDedicatedConflicts(ctx, sqlcgen.ReadDedicatedConflictsParams{
		NodeID: node, PublicIps: ips,
	})
	if err != nil {
		return DedicatedPreview{}, fmt.Errorf("read dedicated conflicts: %w", err)
	}
	return DedicatedPreview{
		InventoryStatus: inv.Status, ConfirmedIPs: len(ips),
		SharedAddresses: conflicts.SharedAddresses, OtherLeases: conflicts.OtherLeases,
		DedicatedLeases: conflicts.DedicatedLeases, Cascades: conflicts.Cascades, NativeLinks: conflicts.NativeLinks, OrdinaryBindings: conflicts.OrdinaryBindings,
	}, nil
}

// ReserveDedicatedInTx is the operator boundary. The caller must hold the
// product and membership locks in a serializable transaction, check the
// live product grant and write the assignment before committing.
func (s *Store) ReserveDedicatedInTx(ctx context.Context, tx pgx.Tx, owner DedicatedOwner, version, productVersion int64, node uuid.UUID, ttl, quarantine time.Duration) (Lease, error) {
	if tx == nil || !owner.valid() || version <= 0 || productVersion <= 0 || node == uuid.Nil || ttl <= 0 || quarantine <= 0 {
		return Lease{}, ErrInvalidRequest
	}
	input := owner.request(version, productVersion, node, ttl, quarantine)
	lease, err := s.reserveTx(ctx, tx, input, true)
	if err != nil {
		return Lease{}, err
	}
	if lease.State != LeaseReserved || lease.Version != 1 {
		return Lease{}, ErrLeaseConflict
	}
	return lease, nil
}

// Recheck the same inventory and lease after any waits for the assignment,
// membership queue or audit. These are time limits even under row locks.
func (s *Store) CheckDedicatedCommit(ctx context.Context, tx pgx.Tx, l Lease) error {
	if tx == nil || l.resource.Scope != ScopeDedicated || l.State != LeaseReserved {
		return ErrLeaseConflict
	}
	inv, err := lockedDedicatedInventory(ctx, tx, l.resource.NodeID, true)
	if err != nil {
		return err
	}
	_, err = s.projectDedicated(l, inv)
	return err
}

// DedicatedAssignmentState reports no state for a non-dedicated source.
// A private reference to someone else's dedicated lease is a conflict.
func DedicatedAssignmentState(ctx context.Context, tx pgx.Tx, o DedicatedOwner, id uuid.UUID) (LeaseState, int64, error) {
	if !o.valid() || id == uuid.Nil || tx == nil {
		return "", 0, ErrInvalidRequest
	}
	rows, err := DedicatedAssignments(ctx, tx, map[uuid.UUID]DedicatedOwner{id: o})
	if err != nil {
		return "", 0, err
	}
	return rows[id].State, rows[id].Version, nil
}

type DedicatedAssignment struct {
	State   LeaseState
	Version int64
}

// DedicatedAssignments classifies all private sources in one operator
// snapshot. A linked lease alone is not proof of a delivered service.
func DedicatedAssignments(ctx context.Context, tx pgx.Tx, owners map[uuid.UUID]DedicatedOwner) (map[uuid.UUID]DedicatedAssignment, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(owners))
	for id, owner := range owners {
		if !owner.valid() || id == uuid.Nil || tx == nil {
			return nil, ErrInvalidRequest
		}
		ids = append(ids, id)
	}
	rows, err := sqlcgen.New(tx).ReadDedicatedAssignments(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("read dedicated assignments: %w", err)
	}
	result := make(map[uuid.UUID]DedicatedAssignment, len(rows))
	for _, row := range rows {
		o, ok := owners[row.ID]
		if !ok || row.OperationKey != o.operation() || row.Product != o.Product.String() || row.UserID != o.User.String() || row.OwnerID != row.UserID || row.Version < 1 {
			return nil, ErrLeaseConflict
		}
		result[row.ID] = DedicatedAssignment{State: LeaseState(row.State), Version: row.Version}
	}
	return result, nil
}

// WithdrawDedicatedInTx revokes a linked lease without making any address
// available for resale. Cleanup still needs receipts from both sides.
func WithdrawDedicatedInTx(ctx context.Context, tx pgx.Tx, o DedicatedOwner, id uuid.UUID, version int64) (int64, error) {
	if !o.valid() || id == uuid.Nil || tx == nil || version < 1 {
		return 0, ErrInvalidRequest
	}
	before, err := loadLease(ctx, tx, id)
	if err != nil {
		return 0, err
	}
	if before.resource.Scope != ScopeDedicated || before.OperationKey != o.operation() || before.Product != o.Product.String() || before.UserID != o.User.String() || before.resource.OwnerID != before.UserID || before.Version != uint64(version) {
		return 0, ErrLeaseConflict
	}
	m := managerForLease(before)
	after, err := m.Revoke(LeaseAction{LeaseID: before.ID, OperationKey: before.OperationKey, Version: before.Version})
	if err != nil {
		return 0, err
	}
	if after.Version != before.Version {
		if err := persistLeaseChange(ctx, tx, before, after); err != nil {
			return 0, err
		}
	}
	return int64(after.Version), nil
}

// Store is the durable boundary for the side-effect-free lease model. It does
// not register HTTP handlers or publish subscriptions.
type Store struct {
	pool         *pgxpool.Pool
	now          func() time.Time
	verifyShared func(context.Context, pgx.Tx, Request) error
	guardShared  func(context.Context, pgx.Tx, SharedState) error
}

// SharedRecoveryCommitHook runs after the reviewed slot rows and pool
// revision have been written, but before the surrounding transaction commits.
// The hook may perform a CAS update for the panel's shared ticket; any error
// rolls back the slot move and the candidate-health change together.
type SharedRecoveryCommitHook func(context.Context, pgx.Tx, SharedState, SharedState, []SharedMove) error

func sharedRecoveryTx(p *sharedTransaction) (pgx.Tx, error) {
	tx, ok := p.db.(pgx.Tx)
	if !ok || tx == nil {
		return nil, errors.New("shared recovery transaction unavailable")
	}
	return tx, nil
}

// WithSharedAuthorization returns an independent store. The reader must
// compare the requested rights to authoritative records and lock those
// records against a concurrent grant/revoke until this transaction ends.
func (s *Store) WithSharedAuthorization(verify func(context.Context, pgx.Tx, Request) error) *Store {
	clone := *s
	clone.verifyShared = verify
	return &clone
}

// WithSharedGuard checks operator preconditions under the pool lock before
// committing changes, using the original snapshot. The callback must not modify the state.
func (s *Store) WithSharedGuard(check func(context.Context, pgx.Tx, SharedState) error) *Store {
	clone := *s
	clone.guardShared = check
	return &clone
}

func (s *Store) beginShared(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin shared transaction: %w", err)
	}
	return tx, nil
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Store) Reserve(ctx context.Context, input LeaseRequest) (Lease, error) {
	return s.reserve(ctx, input, false)
}

func (s *Store) reserve(ctx context.Context, input LeaseRequest, fromInventory bool) (Lease, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return Lease{}, fmt.Errorf("begin exit lease reserve: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	lease, err := s.reserveTx(ctx, tx, input, fromInventory)
	if err != nil {
		return Lease{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		if isReservationConflict(err) {
			return Lease{}, ErrLeaseConflict
		}
		return Lease{}, fmt.Errorf("commit exit lease reserve: %w", err)
	}
	return lease, nil
}

// The caller owns the serializable transaction. Both a new claim and a
// replay must remain rollbackable until its assignment and audit commit.
func (s *Store) reserveTx(ctx context.Context, tx pgx.Tx, input LeaseRequest, fromInventory bool) (Lease, error) {
	queries := sqlcgen.New(tx)
	// The shared-catalog writer takes UPDATE on the same singleton row. Reserve
	// takes a compatible shared lock before its first read, so a configuration
	// snapshot cannot cross a private lease reservation in either direction.
	if _, err := queries.LockExitCatalogForReserve(ctx); err != nil {
		if isReservationConflict(err) {
			return Lease{}, ErrLeaseConflict
		}
		return Lease{}, fmt.Errorf("lock shared exit catalog: %w", err)
	}
	var observed time.Time
	row, err := queries.GetExitLeaseByOperation(ctx, input.OperationKey)
	if err == nil {
		if row.PairedLeaseID != uuid.Nil {
			return Lease{}, ErrLeaseConflict
		}
		lease, loadErr := loadLease(ctx, tx, row.ID)
		if loadErr != nil {
			return Lease{}, loadErr
		}
		if fromInventory {
			if observed, err = s.resolveDedicated(ctx, tx, &input, &lease); err != nil {
				return Lease{}, err
			}
		}
		// Read the clock after FOR UPDATE. A caller can tighten expiry, never defer it.
		if now := s.now().UTC(); now.After(input.Now) {
			input.Now = now
		}
		if err := validateLeaseReplay(input, lease); err != nil {
			return Lease{}, err
		}
		if fromInventory {
			if err := s.checkDedicatedDeadlines(observed, lease.ExpiresAt); err != nil {
				return Lease{}, err
			}
		}
		return lease, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		if isReservationConflict(err) {
			return Lease{}, ErrLeaseConflict
		}
		return Lease{}, fmt.Errorf("read exit lease operation: %w", err)
	}
	if fromInventory {
		if observed, err = s.resolveDedicated(ctx, tx, &input, nil); err != nil {
			return Lease{}, err
		}
	}
	if input.Now.IsZero() {
		input.Now = s.now().UTC()
	}
	manager := NewLeaseManager()
	lease, err := manager.Reserve(input)
	if err != nil {
		return Lease{}, err
	}
	if lease.resource.Scope != ScopePersonal && lease.resource.Scope != ScopeDedicated {
		return Lease{}, ErrDurableScope
	}
	if fromInventory {
		lease.ExpiresAt = lease.ExpiresAt.Truncate(time.Microsecond)
	}
	ip, err := lockExitResource(ctx, queries, lease)
	if err != nil {
		return Lease{}, err
	}
	if err := insertReservation(ctx, queries, lease, ip, uuid.Nil); err != nil {
		return Lease{}, err
	}
	if fromInventory {
		if err := s.checkDedicatedDeadlines(observed, lease.ExpiresAt); err != nil {
			return Lease{}, err
		}
	}
	return lease, nil
}

func (s *Store) resolveDedicated(ctx context.Context, tx pgx.Tx, input *LeaseRequest, prior *Lease) (time.Time, error) {
	c := &input.Candidate
	id, ip := c.ID, c.PublicIP
	if prior != nil {
		if prior.resource.Scope != ScopeDedicated || c.NodeID != prior.resource.NodeID ||
			(id != "" && id != prior.CandidateID) || (ip != "" && ip != prior.PublicIP) ||
			requestFingerprint(input.Request) != prior.requestDigest {
			return time.Time{}, ErrLeaseConflict
		}
		id, ip = prior.CandidateID, prior.PublicIP
	}
	inv, err := lockedDedicatedInventory(ctx, tx, c.NodeID, prior != nil)
	if err != nil {
		return time.Time{}, err
	}
	primary, err := selectDedicatedAddress(inv, id, ip)
	if err != nil {
		return time.Time{}, err
	}
	c.ID, c.PublicIP = primary.ID, primary.PublicIP
	c.State, c.Healthy, c.Confirmed = AddressConfirmed, true, true
	input.Now = s.now().UTC()
	observed, err := time.Parse(time.RFC3339Nano, inv.ObservedAt)
	if err != nil {
		return time.Time{}, ErrUnconfirmed
	}
	return observed, nil
}

func lockedDedicatedInventory(ctx context.Context, tx pgx.Tx, raw string, existing bool) (addressinventory.Inventory, error) {
	var empty addressinventory.Inventory
	node, err := uuid.Parse(raw)
	if err != nil || node == uuid.Nil || node.String() != raw {
		return empty, ErrInvalidRequest
	}
	inv, found, err := addressinventory.ReadLocked(ctx, tx, node)
	if err != nil {
		return empty, fmt.Errorf("read locked dedicated inventory: %w", err)
	}
	if !found || inv.Status != "ready" || inv.NodeID != raw {
		return empty, ErrUnconfirmed
	}
	seen, err := dedicatedConflicts(ctx, tx, node, inv)
	if err != nil {
		return empty, err
	}
	// On replay our own row must be the sole unreleased claim, including
	// matches on a different node behind an identical public NAT.
	var own int64
	if existing {
		own = 1
	}
	if seen.DedicatedLeases != own || seen.OtherLeases != 0 || seen.SharedAddresses != 0 ||
		seen.Cascades != 0 || seen.NativeLinks != 0 || seen.OrdinaryBindings != 0 {
		return empty, ErrLeaseConflict
	}
	return inv, nil
}

// DedicatedAddresses projects a single reservation onto the latest measured
// hosts. Ownership comes from the node claim, including for new and unmeasured
// interfaces. Only confirmed hosts are shown. This grants no traffic rights.
func (s *Store) DedicatedAddresses(ctx context.Context, action LeaseAction, request Request) ([]DedicatedAddress, error) {
	id, err := uuid.Parse(action.LeaseID)
	if err != nil || id == uuid.Nil || id.String() != action.LeaseID {
		return nil, ErrLeaseStale
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, fmt.Errorf("begin dedicated inventory: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	l, err := loadLease(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if l.OperationKey != action.OperationKey || l.Version != action.Version {
		return nil, ErrLeaseStale
	}
	if l.resource.Scope != ScopeDedicated || !replayableLeaseState(l.State) {
		return nil, ErrLeaseState
	}
	if _, ok := request.priority(l.resource); !ok || request.UserID != l.UserID || requestFingerprint(request) != l.requestDigest {
		return nil, ErrNoAccess
	}
	inv, err := lockedDedicatedInventory(ctx, tx, l.resource.NodeID, true)
	if err != nil {
		return nil, err
	}
	return s.projectDedicated(l, inv)
}

// ReservePair is an explicit two-grant sale. Both requests come from the
// trusted product authority. Neither protocol inherits the other's ACL or
// receipts. No endpoints are published by a reservation.
func (s *Store) ReservePair(ctx context.Context, xray, awg LeaseRequest) (Lease, Lease, error) {
	if err := validatePairRequests(xray, awg); err != nil {
		return Lease{}, Lease{}, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return Lease{}, Lease{}, fmt.Errorf("begin paired reservation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	a, b, err := s.reservePairTx(ctx, tx, xray, awg)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		if isReservationConflict(err) || isUniqueViolation(err) {
			return Lease{}, Lease{}, ErrLeaseConflict
		}
		return Lease{}, Lease{}, fmt.Errorf("reserve paired personal address: %w", err)
	}
	return a, b, nil
}

func (s *Store) reservePairTx(ctx context.Context, tx pgx.Tx, xray, awg LeaseRequest) (Lease, Lease, error) {
	q := sqlcgen.New(tx)
	if _, err := q.LockExitCatalogForReserve(ctx); err != nil {
		return Lease{}, Lease{}, fmt.Errorf("lock shared catalog: %w", err)
	}
	// Lock and insert in stable order even when a conflicting request
	// presents this pair's operation keys in reverse.
	k1, k2 := xray.OperationKey, awg.OperationKey
	if k1 > k2 {
		k1, k2 = k2, k1
	}
	first, err := q.GetExitLeaseByOperation(ctx, k1)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, Lease{}, fmt.Errorf("find first paired grant: %w", err)
	}
	existing := err == nil
	second, err := q.GetExitLeaseByOperation(ctx, k2)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, Lease{}, fmt.Errorf("find second paired grant: %w", err)
	}
	if existing != (err == nil) {
		return Lease{}, Lease{}, ErrLeaseConflict
	}
	now := s.now().UTC()
	if existing {
		if k1 != xray.OperationKey {
			first, second = second, first
		}
		if first.PairedLeaseID != second.ID || second.PairedLeaseID != first.ID {
			return Lease{}, Lease{}, ErrLeaseConflict
		}
		a, err := loadLease(ctx, tx, first.ID)
		if err != nil {
			return Lease{}, Lease{}, err
		}
		b, err := loadLease(ctx, tx, second.ID)
		if err != nil {
			return Lease{}, Lease{}, err
		}
		if now.After(xray.Now) {
			xray.Now = now
		}
		if now.After(awg.Now) {
			awg.Now = now
		}
		if err := validateLeaseReplay(xray, a); err != nil {
			return Lease{}, Lease{}, err
		}
		if err := validateLeaseReplay(awg, b); err != nil {
			return Lease{}, Lease{}, err
		}
		return a, b, nil
	}
	xray.Now, awg.Now = now, now
	a, err := NewLeaseManager().Reserve(xray)
	if err != nil {
		return Lease{}, Lease{}, err
	}
	b, err := NewLeaseManager().Reserve(awg)
	if err != nil {
		return Lease{}, Lease{}, err
	}
	// The pair validator establishes one physical address, node and scope.
	// Take exactly the same resource locks as a single sale, once.
	ip, err := lockExitResource(ctx, q, a)
	if err != nil {
		return Lease{}, Lease{}, err
	}
	// Resource contention must not consume a grant's lifetime before
	// the physical address has even been acquired.
	now = s.now().UTC().Truncate(time.Microsecond)
	a.ExpiresAt, b.ExpiresAt = now.Add(a.ttl).Truncate(time.Microsecond), now.Add(b.ttl).Truncate(time.Microsecond)
	left, right := a, b
	if k1 != xray.OperationKey {
		left, right = right, left
	}
	if err := insertReservation(ctx, q, left, ip, uuid.MustParse(right.ID)); err != nil {
		return Lease{}, Lease{}, err
	}
	if err := insertReservation(ctx, q, right, ip, uuid.MustParse(left.ID)); err != nil {
		return Lease{}, Lease{}, err
	}
	now = s.now().UTC()
	if !now.Before(a.ExpiresAt) || !now.Before(b.ExpiresAt) {
		return Lease{}, Lease{}, ErrExpired
	}
	return a, b, nil
}

func lockExitResource(ctx context.Context, queries *sqlcgen.Queries, lease Lease) (netip.Addr, error) {
	publicIP, err := netip.ParseAddr(lease.PublicIP)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("parse exit lease public IP: %w", err)
	}
	lockedIPs, err := queries.LockExitLeasePublicIP(ctx, publicIP)
	if err == nil && len(lockedIPs) > 0 {
		return netip.Addr{}, ErrLeaseConflict
	} else if err != nil {
		if isReservationConflict(err) {
			return netip.Addr{}, ErrLeaseConflict
		}
		return netip.Addr{}, fmt.Errorf("lock exit lease IP: %w", err)
	}
	if lease.resource.NodeID != "" {
		if lockErr := queries.LockExitLeaseNodeAdvisory(ctx, lease.resource.NodeID); lockErr != nil {
			return netip.Addr{}, fmt.Errorf("lock exit lease node anchor: %w", lockErr)
		}
		nodeLocks, lockErr := queries.LockExitLeaseNode(ctx, lease.resource.NodeID)
		if lockErr != nil {
			return netip.Addr{}, fmt.Errorf("lock exit lease node: %w", lockErr)
		}
		for _, nodeLock := range nodeLocks {
			if lease.resource.Scope == ScopeDedicated || nodeLock.Dedicated {
				return netip.Addr{}, ErrLeaseConflict
			}
		}
	}
	sharedConflict, err := queries.HasSharedExitConflict(ctx, sqlcgen.HasSharedExitConflictParams{
		PublicIp: publicIP.String(), ResourceScope: string(lease.resource.Scope), NodeID: lease.resource.NodeID,
	})
	if err != nil {
		if isReservationConflict(err) {
			return netip.Addr{}, ErrLeaseConflict
		}
		return netip.Addr{}, fmt.Errorf("check shared exit conflict: %w", err)
	}
	if sharedConflict {
		return netip.Addr{}, ErrLeaseConflict
	}
	return publicIP, nil
}

func insertReservation(ctx context.Context, queries *sqlcgen.Queries, lease Lease, publicIP netip.Addr, partner uuid.UUID) error {
	leaseID, err := uuid.Parse(lease.ID)
	if err != nil {
		return fmt.Errorf("parse exit lease ID: %w", err)
	}
	_, err = queries.InsertExitLease(ctx, sqlcgen.InsertExitLeaseParams{
		ID: leaseID, Column25: partner, OperationKey: lease.OperationKey, Version: int64(lease.Version), State: string(lease.State),
		UserID: lease.UserID, SquadID: lease.SquadID, PoolID: lease.PoolID, Product: lease.Product, Protocol: lease.Protocol,
		CandidateID: lease.CandidateID, NodeID: lease.resource.NodeID, Column12: publicIP, ExpiresAt: lease.ExpiresAt,
		TtlNanos: lease.ttl.Nanoseconds(), QuarantineNanos: lease.quarantine.Nanoseconds(), RequestDigest: lease.requestDigest,
		ResourceScope: string(lease.resource.Scope), OwnerID: lease.resource.OwnerID, GroupID: lease.resource.GroupID,
		CandidateWeight: int32(lease.resource.Weight), CandidateCapacity: int32(lease.resource.Capacity), CandidateHealthy: lease.resource.Healthy,
		CandidateConfirmed: lease.resource.Confirmed, CandidateState: string(lease.resource.State),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return ErrLeaseConflict
		}
		if isReservationConflict(err) {
			return ErrLeaseConflict
		}
		return fmt.Errorf("insert exit lease: %w", err)
	}
	err = queries.InsertExitLeaseNodeLock(ctx, sqlcgen.InsertExitLeaseNodeLockParams{NodeID: lease.resource.NodeID, LeaseID: leaseID, Dedicated: lease.resource.Scope == ScopeDedicated})
	if err != nil {
		return fmt.Errorf("insert exit lease node lock: %w", err)
	}
	return nil
}

func (s *Store) Apply(ctx context.Context, receipt ApplyReceipt, now time.Time) (Lease, error) {
	return s.mutate(ctx, receipt.LeaseID, receipt.OperationKey, receipt.Version, func(m *LeaseManager) (Lease, error) { return m.Apply(receipt, now) })
}

func (s *Store) ConfirmExternalIP(ctx context.Context, proof ExternalIPProof) (Lease, error) {
	return s.mutate(ctx, proof.LeaseID, proof.OperationKey, proof.Version, func(m *LeaseManager) (Lease, error) { return m.ConfirmExternalIP(proof) })
}

func (s *Store) Activate(ctx context.Context, action LeaseAction, now time.Time) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Activate(action, now) })
}

func (s *Store) Pause(ctx context.Context, action LeaseAction) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Pause(action) })
}

func (s *Store) Resume(ctx context.Context, action LeaseAction, now time.Time) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Resume(action, now) })
}

func (s *Store) Renew(ctx context.Context, action LeaseAction, ttl time.Duration, now time.Time) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Renew(action, ttl, now) })
}

// ExpireDueDedicated starts withdrawal for one bounded batch using the
// database clock. The scheduler never supplies a deadline or a receipt.
// Concurrent renewals and withdrawals are reconsidered on the next tick.
func (s *Store) ExpireDueDedicated(ctx context.Context) (int64, error) {
	n, err := sqlcgen.New(s.pool).ExpireDueDedicated(ctx)
	if err != nil {
		return 0, fmt.Errorf("expire dedicated leases: %w", err)
	}
	return n, nil
}

func (s *Store) Expire(ctx context.Context, action LeaseAction, now time.Time) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Expire(action, now) })
}

func (s *Store) Revoke(ctx context.Context, action LeaseAction) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Revoke(action) })
}

func (s *Store) Reauthorize(ctx context.Context, action LeaseAction, request Request) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) { return m.Reauthorize(action, request) })
}

func (s *Store) Cleanup(ctx context.Context, receipt CleanupReceipt) (Lease, error) {
	return s.mutate(ctx, receipt.LeaseID, receipt.OperationKey, receipt.Version, func(m *LeaseManager) (Lease, error) {
		return m.Cleanup(trustedCleanupReceipt(receipt, s.now()))
	})
}

func replayCandidate(input LeaseRequest, lease Lease) (Candidate, error) {
	if input.Candidate.ID != "" && input.Candidate.ID != lease.CandidateID {
		return Candidate{}, ErrLeaseConflict
	}
	if len(input.Candidates) > 0 {
		var selected Candidate
		matches := 0
		for _, candidate := range input.Candidates {
			if candidate.ID != lease.CandidateID {
				continue
			}
			canonical, err := canonicalPublicIP(candidate.PublicIP)
			if err != nil {
				return Candidate{}, ErrLeaseConflict
			}
			candidate.PublicIP = canonical
			selected = candidate
			matches++
		}
		if matches != 1 {
			return Candidate{}, ErrLeaseConflict
		}
		return selected, nil
	}
	if input.Candidate.ID == "" {
		return Candidate{}, ErrLeaseConflict
	}
	candidate := input.Candidate
	canonical, err := canonicalPublicIP(candidate.PublicIP)
	if err != nil {
		return Candidate{}, ErrLeaseConflict
	}
	candidate.PublicIP = canonical
	return candidate, nil
}

func validateReplayCandidate(input LeaseRequest, lease Lease) (Candidate, error) {
	candidate, err := replayCandidate(input, lease)
	if err != nil || !sameCandidateIdentity(candidate, lease.resource) {
		return Candidate{}, ErrLeaseConflict
	}
	if !candidate.Healthy || !candidate.Confirmed || candidate.State != AddressConfirmed {
		return Candidate{}, ErrUnconfirmed
	}
	return candidate, nil
}

func replayableLeaseState(state LeaseState) bool {
	switch state {
	case LeaseReserved, LeaseApplying, LeaseActive, LeasePaused:
		return true
	case LeaseWithdrawing, LeaseQuarantine, LeaseReleased:
		return false
	default:
		return false
	}
}

func trustedCleanupReceipt(receipt CleanupReceipt, now time.Time) CleanupReceipt {
	receipt.At = now.UTC()
	return receipt
}

func sameCandidateIdentity(candidate, stored Candidate) bool {
	candidate.Healthy, candidate.Confirmed, candidate.State = stored.Healthy, stored.Confirmed, stored.State
	return reflect.DeepEqual(candidate, stored)
}

func (s *Store) Release(ctx context.Context, action LeaseAction) (Lease, error) {
	return s.mutate(ctx, action.LeaseID, action.OperationKey, action.Version, func(m *LeaseManager) (Lease, error) {
		// A future caller timestamp must not shorten quarantine.
		if now := s.now().UTC(); action.Now.IsZero() || now.Before(action.Now) {
			action.Now = now
		}
		return m.Release(action)
	})
}

func (s *Store) mutate(ctx context.Context, id string, operationKey string, version uint64, fn func(*LeaseManager) (Lease, error)) (Lease, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return Lease{}, fmt.Errorf("begin exit lease transition: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	parsedID, err := uuid.Parse(id)
	if err != nil {
		return Lease{}, ErrLeaseStale
	}
	before, err := loadLease(ctx, tx, parsedID)
	if err != nil {
		return Lease{}, err
	}
	if before.OperationKey != operationKey || before.Version != version {
		return Lease{}, ErrLeaseStale
	}
	manager := managerForLease(before)
	returned, callErr := fn(manager)
	current, exists := manager.leases[id]
	if !exists {
		return Lease{}, callErr
	}
	changed := !reflect.DeepEqual(current, before)
	if changed {
		if err := persistLeaseChange(ctx, tx, before, current); err != nil {
			return Lease{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Lease{}, fmt.Errorf("commit exit lease transition: %w", err)
	}
	if callErr != nil {
		if changed {
			return current, callErr
		}
		return returned, callErr
	}
	return current, nil
}

func managerForLease(lease Lease) *LeaseManager {
	m := NewLeaseManager()
	working := cloneLease(lease)
	m.leases[lease.ID] = working
	m.byKey[lease.OperationKey] = lease.ID
	m.resources[lease.PublicIP] = map[string]struct{}{lease.ID: {}}
	if lease.resource.NodeID != "" {
		m.nodes[nodeConflictKey(lease.resource.NodeID)] = map[string]struct{}{lease.ID: {}}
	}
	return m
}

func persistLeaseChange(ctx context.Context, tx pgx.Tx, before, current Lease) error {
	queries := sqlcgen.New(tx)
	leaseID, err := uuid.Parse(current.ID)
	if err != nil {
		return fmt.Errorf("parse exit lease ID: %w", err)
	}
	if before.Protocol != current.Protocol {
		paired, err := queries.IsPairedExitLease(ctx, leaseID)
		if err != nil {
			return fmt.Errorf("check paired lease: %w", err)
		}
		if paired {
			return ErrLeaseConflict
		}
	}
	var quarantine *time.Time
	if !current.QuarantineUntil.IsZero() {
		value := current.QuarantineUntil.UTC()
		quarantine = &value
	}
	affected, err := queries.UpdateExitLeaseCAS(ctx, sqlcgen.UpdateExitLeaseCASParams{
		ID: leaseID, Version: int64(current.Version), State: string(current.State), Product: current.Product,
		Protocol: current.Protocol, SquadID: current.SquadID, Column7: current.ExternalIP, ExpiresAt: current.ExpiresAt,
		QuarantineUntil: quarantine, RequestDigest: current.requestDigest, Version_2: int64(before.Version), OperationKey: before.OperationKey,
	})
	if err != nil || affected != 1 {
		if err == nil {
			err = ErrLeaseStale
		}
		return fmt.Errorf("persist exit lease CAS: %w", err)
	}
	if len(current.Applied) < len(before.Applied) {
		if err := queries.DeleteExitLeaseReceipts(ctx, leaseID); err != nil {
			return fmt.Errorf("reset exit lease receipts: %w", err)
		}
	}
	for side, receipt := range current.Applied {
		if _, ok := before.Applied[side]; !ok {
			publicIP, err := netip.ParseAddr(receipt.PublicIP)
			if err != nil {
				return fmt.Errorf("parse exit lease receipt public IP: %w", err)
			}
			if err := queries.InsertExitLeaseReceipt(ctx, sqlcgen.InsertExitLeaseReceiptParams{LeaseID: leaseID, Side: string(side), Version: int64(receipt.Version), Column4: publicIP}); err != nil {
				return fmt.Errorf("persist exit lease receipt: %w", err)
			}
		}
	}
	for side, receipt := range current.Cleaned {
		if _, ok := before.Cleaned[side]; !ok {
			publicIP, err := netip.ParseAddr(receipt.PublicIP)
			if err != nil {
				return fmt.Errorf("parse exit lease cleanup public IP: %w", err)
			}
			if err := queries.InsertExitLeaseCleanup(ctx, sqlcgen.InsertExitLeaseCleanupParams{LeaseID: leaseID, Side: string(side), Version: int64(receipt.Version), Column4: publicIP, SessionsClosed: receipt.SessionsClosed, ForwardsClosed: receipt.ForwardsClosed, CleanedAt: receipt.At}); err != nil {
				return fmt.Errorf("persist exit lease cleanup: %w", err)
			}
		}
	}
	if current.State == LeaseReleased && before.State != LeaseReleased {
		if err := queries.DeleteExitLeaseNodeLock(ctx, sqlcgen.DeleteExitLeaseNodeLockParams{NodeID: current.resource.NodeID, LeaseID: leaseID}); err != nil {
			return fmt.Errorf("release exit lease node lock: %w", err)
		}
	}
	return nil
}

func pairedLeaseID(ctx context.Context, tx pgx.Tx, key string) (uuid.UUID, error) {
	row, err := sqlcgen.New(tx).GetExitLeaseByOperation(ctx, key)
	if err != nil {
		return uuid.Nil, fmt.Errorf("read paired lease: %w", err)
	}
	if row.PairedLeaseID == uuid.Nil {
		return uuid.Nil, ErrLeaseConflict
	}
	return row.PairedLeaseID, nil
}

func loadLease(ctx context.Context, tx pgx.Tx, id uuid.UUID) (Lease, error) {
	queries := sqlcgen.New(tx)
	row, err := queries.GetExitLease(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Lease{}, ErrLeaseStale
		}
		return Lease{}, fmt.Errorf("load exit lease: %w", err)
	}
	var lease Lease
	externalIP, err := sqlcText(row.ExternalIp)
	if err != nil {
		return Lease{}, fmt.Errorf("load exit lease external IP: %w", err)
	}
	lease.ID, lease.OperationKey, lease.Version = row.ID.String(), row.OperationKey, uint64(row.Version)
	lease.State, lease.UserID, lease.SquadID, lease.PoolID = LeaseState(row.State), row.UserID, row.SquadID, row.PoolID
	lease.Product, lease.Protocol, lease.CandidateID = row.Product, row.Protocol, row.CandidateID
	lease.requestDigest = row.RequestDigest
	lease.PublicIP, lease.ExternalIP, lease.ExpiresAt = row.PublicIp, externalIP, row.ExpiresAt
	lease.resource.NodeID, lease.resource.OwnerID, lease.resource.GroupID = row.NodeID, row.OwnerID, row.GroupID
	lease.resource.ID, lease.resource.PoolID, lease.resource.PublicIP = lease.CandidateID, lease.PoolID, row.PublicIp
	lease.resource.Scope, lease.resource.State = Scope(row.ResourceScope), AddressState(row.CandidateState)
	lease.resource.Weight, lease.resource.Capacity = int(row.CandidateWeight), int(row.CandidateCapacity)
	lease.resource.Healthy, lease.resource.Confirmed = row.CandidateHealthy, row.CandidateConfirmed
	lease.ttl, lease.quarantine = time.Duration(row.TtlNanos), time.Duration(row.QuarantineNanos)
	if row.QuarantineUntil != nil {
		lease.QuarantineUntil = row.QuarantineUntil.UTC()
	}
	lease.Applied = make(map[LeaseSide]ApplyReceipt)
	lease.Cleaned = make(map[LeaseSide]CleanupReceipt)
	receipts, err := queries.ListExitLeaseReceipts(ctx, id)
	if err != nil {
		return Lease{}, fmt.Errorf("load exit lease receipts: %w", err)
	}
	for _, row := range receipts {
		receipt := ApplyReceipt{LeaseID: id.String(), OperationKey: lease.OperationKey, Side: LeaseSide(row.Side), Version: uint64(row.Version), PublicIP: row.PublicIp}
		lease.Applied[receipt.Side] = receipt
	}
	cleanups, err := queries.ListExitLeaseCleanups(ctx, id)
	if err != nil {
		return Lease{}, fmt.Errorf("load exit lease cleanups: %w", err)
	}
	for _, row := range cleanups {
		receipt := CleanupReceipt{LeaseID: id.String(), OperationKey: lease.OperationKey, Side: LeaseSide(row.Side), Version: uint64(row.Version), PublicIP: row.PublicIp, SessionsClosed: row.SessionsClosed, ForwardsClosed: row.ForwardsClosed, At: row.CleanedAt}
		lease.Cleaned[receipt.Side] = receipt
	}
	return lease, nil
}

func sqlcText(value interface{}) (string, error) {
	switch typed := value.(type) {
	case nil:
		return "", nil
	case string:
		return typed, nil
	case []byte:
		return string(typed), nil
	default:
		return "", fmt.Errorf("unexpected text type %T", value)
	}
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isReservationConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40001" || pgErr.Code == "40P01")
}

// VerifyAssignment checks a private lease in the caller's snapshot. The single
// SELECT takes no row locks and is safe in a read-only transaction. A positive
// result is evidence for this reference only, not a routing decision.
func VerifyAssignment(ctx context.Context, tx pgx.Tx, leaseID uuid.UUID, version int64, productID, userID uuid.UUID, now time.Time) (bool, error) {
	if tx == nil || leaseID == uuid.Nil || version <= 0 || productID == uuid.Nil || userID == uuid.Nil || now.IsZero() {
		return false, nil
	}
	ref := sqlcgen.GetAssignmentProofParams{
		ID: leaseID, Version: version, Product: productID.String(), UserID: userID.String(), ExpiresAt: now,
	}
	row, err := sqlcgen.New(tx).GetAssignmentProof(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read assignment proof: %w", err)
	}
	if _, err := canonicalPublicIP(row.PublicIp); err != nil {
		return false, nil
	}
	request := Request{
		UserID: ref.UserID, Product: ref.Product, SquadID: row.SquadID, PoolID: row.PoolID, Protocol: row.Protocol,
	}
	return request.matchesPrivateGrant(Scope(row.ResourceScope), row.CandidateID, row.NodeID, row.RequestDigest), nil
}

// ResolvePersonalSource admits no fallback route. It combines the durable
// assignment proof with the current node inventory and returns only a direct,
// IPv4, personal Xray source whose address identity and observed public IP are
// unchanged. The proof query is read-only and does not lock the lease row.
func ResolvePersonalSource(ctx context.Context, tx pgx.Tx, leaseID uuid.UUID, version int64, productID, userID, nodeID uuid.UUID, snapshot AddressSnapshot, now time.Time) (PersonalSource, error) {
	return resolvePersonalSource(ctx, tx, leaseID, version, productID, userID, nodeID, snapshot, now, "xray", ScopePersonal)
}

// ResolveAWGSource admits only an active personal AmneziaWG lease. It never
// falls back to Xray, shared, group or ordinary membership access.
func ResolveAWGSource(ctx context.Context, tx pgx.Tx, leaseID uuid.UUID, version int64, productID, userID, nodeID uuid.UUID, snapshot AddressSnapshot, now time.Time) (PersonalSource, error) {
	return resolvePersonalSource(ctx, tx, leaseID, version, productID, userID, nodeID, snapshot, now, "amneziawg", ScopePersonal)
}

func resolvePersonalSource(ctx context.Context, tx pgx.Tx, leaseID uuid.UUID, version int64, productID, userID, nodeID uuid.UUID, snapshot AddressSnapshot, now time.Time, protocol string, scope Scope) (PersonalSource, error) {
	if tx == nil || leaseID == uuid.Nil || version <= 0 || productID == uuid.Nil || userID == uuid.Nil || nodeID == uuid.Nil || now.IsZero() {
		return PersonalSource{}, ErrInvalidRequest
	}
	verified, err := VerifyAssignment(ctx, tx, leaseID, version, productID, userID, now)
	if err != nil {
		return PersonalSource{}, err
	}
	if !verified {
		return PersonalSource{}, ErrNoAccess
	}
	proof, err := sqlcgen.New(tx).GetAssignmentProof(ctx, sqlcgen.GetAssignmentProofParams{
		ID: leaseID, Version: version, Product: productID.String(), UserID: userID.String(), ExpiresAt: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PersonalSource{}, ErrNoAccess
	}
	if err != nil {
		return PersonalSource{}, fmt.Errorf("read personal assignment proof: %w", err)
	}
	if proof.NodeID != nodeID.String() || proof.Protocol != protocol || proof.ResourceScope != string(scope) || !proof.ExpiresAt.After(now) {
		return PersonalSource{}, ErrNoAccess
	}
	publicIP, err := netip.ParseAddr(proof.PublicIp)
	if err != nil || !publicIP.Is4() || publicIP.Is4In6() {
		return PersonalSource{}, ErrUnconfirmed
	}
	return resolvePersonalSnapshot(snapshot, proof.CandidateID, publicIP.String(), nodeID, now, proof.ExpiresAt)
}

// SharedSourceProof validates the current shared reservation for one product
// and user against the supplied node inventory. The pool identity is derived
// from the product; callers cannot select an arbitrary pool or address.
//
// All reads are ordinary sqlc reads. The caller owns transaction isolation and
// any ticket/authorization checks needed before applying the proof.
func SharedSourceProof(ctx context.Context, tx pgx.Tx, productID, userID, nodeID uuid.UUID, snapshot AddressSnapshot, now time.Time) (SharedProof, error) {
	if tx == nil || productID == uuid.Nil || userID == uuid.Nil || nodeID == uuid.Nil || now.IsZero() {
		return SharedProof{}, ErrInvalidRequest
	}
	now = now.UTC()
	poolID := SharedXrayPoolID(productID)
	q := sqlcgen.New(tx)

	header, err := q.ReadSharedPoolRevision(ctx, poolID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SharedProof{}, ErrNoAccess
	}
	if err != nil {
		return SharedProof{}, fmt.Errorf("read shared pool revision: %w", err)
	}
	if header.PoolID != poolID || header.Revision < 0 {
		return SharedProof{}, ErrConflict
	}

	assignments, err := q.ListSharedAssignments(ctx, poolID)
	if err != nil {
		return SharedProof{}, fmt.Errorf("read shared assignments: %w", err)
	}
	assignment, err := findSharedAssignment(assignments, poolID, userID, productID)
	if err != nil {
		return SharedProof{}, err
	}
	squadID, err := uuid.Parse(assignment.SquadID)
	if err != nil || squadID == uuid.Nil || squadID.String() != assignment.SquadID {
		return SharedProof{}, ErrConflict
	}

	candidates, err := q.ListSharedCandidates(ctx, poolID)
	if err != nil {
		return SharedProof{}, fmt.Errorf("read shared candidates: %w", err)
	}
	candidate, err := findSharedCandidateRow(candidates, poolID, assignment.CandidateID, nodeID)
	if err != nil {
		return SharedProof{}, err
	}
	publicIP, err := canonicalPublicIP(candidate.PublicIp)
	if err != nil {
		return SharedProof{}, ErrNoAccess
	}
	parsedPublicIP, err := netip.ParseAddr(publicIP)
	if err != nil || !parsedPublicIP.Is4() || parsedPublicIP.Is4In6() {
		return SharedProof{}, ErrNoAccess
	}
	if candidate.DedicatedConflict {
		// This is a definitive policy denial. Withdraw the old receipt
		// instead of treating the address as a transient delivery failure.
		return SharedProof{}, ErrNoAccess
	}
	if !candidate.Healthy {
		return SharedProof{}, ErrUnavailable
	}
	if !candidate.Confirmed {
		return SharedProof{}, ErrUnconfirmed
	}

	observedAt, err := validateSnapshot(snapshot)
	if err != nil {
		return SharedProof{}, err
	}
	expiresAt := observedAt.Add(addressinventory.MaxAge)
	if !expiresAt.After(now) {
		return SharedProof{}, ErrExpired
	}
	source, err := resolvePersonalSnapshot(snapshot, candidate.CandidateID, publicIP, nodeID, now, expiresAt)
	if err != nil {
		return SharedProof{}, err
	}
	return SharedProof{Source: source, SquadID: squadID, Revision: header.Revision}, nil
}

// AWGPeerGrant records an operator decision, never a data-plane ACK.
type AWGPeerGrant sqlcgen.PanelExitLeaseAwgGrant

func ReadAWGPeerGrant(ctx context.Context, tx pgx.Tx, device uuid.UUID) (AWGPeerGrant, bool, error) {
	row, err := sqlcgen.New(tx).ReadAWGPeerGrant(ctx, device)
	if errors.Is(err, pgx.ErrNoRows) {
		return AWGPeerGrant{}, false, nil
	}
	if err != nil {
		return AWGPeerGrant{}, false, fmt.Errorf("read AWG grant: %w", err)
	}
	return AWGPeerGrant(row), true, nil
}

// AWGLeaseTarget only discovers the target. ResolveAWGSource must still
// validate the lease, address and observation in this same transaction.
func AWGLeaseTarget(ctx context.Context, tx pgx.Tx, lease uuid.UUID, version int64, owner uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	row, err := sqlcgen.New(tx).ReadAWGLeaseTarget(ctx, sqlcgen.ReadAWGLeaseTargetParams{ID: lease, Version: version})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, uuid.Nil, fmt.Errorf("read AWG target: %w", err)
	}
	product, pe := uuid.Parse(row.Product)
	node, ne := uuid.Parse(row.NodeID)
	if pe != nil || ne != nil || product == uuid.Nil || node == uuid.Nil || product.String() != row.Product || node.String() != row.NodeID || owner == uuid.Nil || owner.String() != row.UserID {
		return uuid.Nil, uuid.Nil, ErrNoAccess
	}
	return product, node, nil
}

func SaveAWGPeerGrant(ctx context.Context, tx pgx.Tx, g AWGPeerGrant, expected int64) error {
	q := sqlcgen.New(tx)
	var n int64
	var err error
	switch {
	case g.Revoked:
		n, err = q.RevokeAWGPeerGrant(ctx, sqlcgen.RevokeAWGPeerGrantParams{DeviceID: g.DeviceID, Expected: expected})
	case expected == 0:
		n, err = q.CreateAWGPeerGrant(ctx, sqlcgen.CreateAWGPeerGrantParams{
			DeviceID: g.DeviceID, OwnerID: g.OwnerID, ProfileID: g.ProfileID, BindingID: g.BindingID, EntryNodeID: g.EntryNodeID, ExitNodeID: g.ExitNodeID,
			ProductID: g.ProductID, LeaseID: g.LeaseID, DeviceRevision: g.DeviceRevision, DeliveryRevision: g.DeliveryRevision, LeaseVersion: g.LeaseVersion})
	default:
		n, err = q.ReplaceAWGPeerGrant(ctx, sqlcgen.ReplaceAWGPeerGrantParams{
			DeviceID: g.DeviceID, OwnerID: g.OwnerID, ProfileID: g.ProfileID, BindingID: g.BindingID, EntryNodeID: g.EntryNodeID, ExitNodeID: g.ExitNodeID,
			ProductID: g.ProductID, LeaseID: g.LeaseID, DeviceRevision: g.DeviceRevision, DeliveryRevision: g.DeliveryRevision, LeaseVersion: g.LeaseVersion, Expected: expected})
	}
	if err != nil {
		return fmt.Errorf("write AWG grant: %w", err)
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

// RevokeAWGProductGrants is part of the same commit as the denial.
// A later allow must not resurrect an earlier routing decision.
func RevokeAWGProductGrants(ctx context.Context, tx pgx.Tx, product uuid.UUID, owners []uuid.UUID) error {
	if err := sqlcgen.New(tx).RevokeAWGProductGrants(ctx, sqlcgen.RevokeAWGProductGrantsParams{ProductID: product, Owners: owners}); err != nil {
		return fmt.Errorf("invalidate AWG product grants: %w", err)
	}
	return nil
}

func ActiveAWGPeerGrants(ctx context.Context, tx pgx.Tx, owner uuid.UUID) ([]AWGPeerGrant, error) {
	rows, err := sqlcgen.New(tx).ListActiveAWGPeerGrants(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("list active AWG grants: %w", err)
	}
	grants := make([]AWGPeerGrant, len(rows))
	for i, row := range rows {
		grants[i] = AWGPeerGrant(row)
	}
	return grants, nil
}

// CheckRegionalExit uses the same node and public-IP claims as dedicated
// reservations. A removed, offline node need not prove continued service.
func CheckRegionalExit(ctx context.Context, tx pgx.Tx, id, region, direction uuid.UUID, removed bool) (RegionalExitEvidence, bool, error) {
	var e RegionalExitEvidence
	inv, found, err := addressinventory.ReadLocked(ctx, tx, id)
	if err != nil {
		return e, false, fmt.Errorf("read regional exit inventory: %w", err)
	}
	if !found {
		return e, false, nil
	}
	c, err := dedicatedConflicts(ctx, tx, id, inv)
	if err != nil {
		return e, false, err
	}
	if c.DedicatedLeases != 0 {
		if !removed {
			return e, false, nil
		}
		detachable, err := sqlcgen.New(tx).CanDetachRegionalConflict(ctx, sqlcgen.CanDetachRegionalConflictParams{NodeID: id, DirectionID: direction, RegionID: region})
		if err != nil {
			return e, false, fmt.Errorf("check regional exit detachment: %w", err)
		}
		if !detachable {
			return e, false, nil
		}
	}
	if c.OtherLeases != 0 || c.SharedAddresses != 0 || c.NativeLinks != 0 || c.OrdinaryBindings != 0 {
		return e, false, nil
	}
	if removed {
		pinned, err := sqlcgen.New(tx).HasRegionalExitClaim(ctx, sqlcgen.HasRegionalExitClaimParams{NodeID: id, DirectionID: direction, RegionID: region})
		if err != nil {
			return e, false, fmt.Errorf("read regional exit claim: %w", err)
		}
		e.ClaimBeforeRemoval = !pinned
	}
	if !removed || e.ClaimBeforeRemoval {
		a, err := selectDedicatedAddress(inv, "", "")
		if err != nil {
			return e, false, nil
		}
		for _, candidate := range inv.Addresses {
			if candidate.State == "conflict" || (candidate.Kind == "host" && candidate.Up && candidate.ID != a.ID) {
				return e, false, nil
			}
		}
		at, err := time.Parse(time.RFC3339Nano, inv.ObservedAt)
		if err != nil {
			return e, false, nil
		}
		e.Until = at.Add(addressinventory.MaxAge)
		taken, err := sqlcgen.New(tx).OtherRegionalClaim(ctx, sqlcgen.OtherRegionalClaimParams{NodeID: id, RegionID: region, DirectionID: direction, PublicIp: a.PublicIP})
		if err != nil {
			return e, false, fmt.Errorf("check overlapping regional exit claim: %w", err)
		}
		if taken {
			return e, false, nil
		}
		e.NAT = sha256.Sum256([]byte(a.PublicIP))
	}
	data, err := json.Marshal([]any{inv, inv.Generation, inv.Revision, inv.ExpectationVersion, c})
	if err != nil {
		return e, false, fmt.Errorf("encode regional exit evidence: %w", err)
	}
	e.Stamp = sha256.Sum256(data)
	return e, true, nil
}

// ManagedRegionalDirections protects stable tags in the ordinary editor.
func ManagedRegionalDirections(ctx context.Context, tx pgx.Tx, cascade uuid.UUID) ([]uuid.UUID, error) {
	directions, err := sqlcgen.New(tx).ManagedRegionalDirections(ctx, cascade)
	if err != nil {
		return directions, fmt.Errorf("read managed regional directions: %w", err)
	}
	return directions, nil
}

// BlockedRegionalCascades is read in the same snapshot as subscription
// hosts. It grants no rights and does not acknowledge node withdrawal.
func BlockedRegionalCascades(ctx context.Context, tx pgx.Tx) ([]uuid.UUID, error) {
	cascades, err := sqlcgen.New(tx).BlockedRegionalCascades(ctx)
	if err != nil {
		return cascades, fmt.Errorf("read blocked regional cascades: %w", err)
	}
	return cascades, nil
}

// ClaimRegionalExit runs while the member belongs to the direction.
// Fence writers racing the earlier snapshot, including first removal.
func ClaimRegionalExit(ctx context.Context, tx pgx.Tx, id, region, direction uuid.UUID) error {
	if tx == nil || id == uuid.Nil || region == uuid.Nil || direction == uuid.Nil {
		return ErrInvalidRequest
	}
	inv, found, err := addressinventory.ReadLocked(ctx, tx, id)
	if err != nil {
		return fmt.Errorf("read regional claim inventory: %w", err)
	}
	if !found {
		return ErrUnconfirmed
	}
	a, err := selectDedicatedAddress(inv, "", "")
	if err != nil {
		return err
	}
	n, err := sqlcgen.New(tx).ClaimRegionalExit(ctx, sqlcgen.ClaimRegionalExitParams{NodeID: id, RegionID: region, DirectionID: direction, PublicIp: a.PublicIP})
	if err != nil {
		return fmt.Errorf("claim regional exit: %w", err)
	}
	if n != 1 {
		return ErrLeaseConflict
	}
	return nil
}

// ChangePairInTx requires the caller's serializable product and membership
// transaction. Every error must abort that transaction.
func ChangePairInTx(ctx context.Context, tx pgx.Tx, c PairChange) (PairResult, error) {
	if tx == nil || c.UserID == uuid.Nil || c.ProductID == uuid.Nil || c.LeaseID == uuid.Nil || c.LeaseVersion <= 0 || c.AWGVersion <= 0 || c.LeaseVersion == math.MaxInt64 || c.AWGVersion == math.MaxInt64 {
		return PairResult{}, ErrLeaseStale
	}
	x, err := loadLease(ctx, tx, c.LeaseID)
	if err != nil {
		return PairResult{}, err
	}
	if x.UserID != c.UserID.String() || x.Product != c.ProductID.String() || x.Protocol != "xray" || x.Version != uint64(c.LeaseVersion) || x.resource.Scope != ScopePersonal {
		return PairResult{}, ErrLeaseStale
	}
	other, err := pairedLeaseID(ctx, tx, x.OperationKey)
	if err != nil {
		return PairResult{}, err
	}
	a, err := loadLease(ctx, tx, other)
	if err != nil {
		return PairResult{}, err
	}
	if a.UserID != x.UserID || a.Protocol != "amneziawg" || a.Version != uint64(c.AWGVersion) || a.resource.Scope != ScopePersonal || a.State != x.State || a.PublicIP != x.PublicIP || a.CandidateID != x.CandidateID || a.resource.NodeID != x.resource.NodeID {
		return PairResult{}, ErrLeaseStale
	}
	// Read the clock after acquiring both row locks. Renewal adds paid time
	// to each remaining reservation and cannot reactivate either protocol.
	now := time.Now().UTC().Truncate(time.Microsecond)
	nextX, err := c.transition(x, now)
	if err != nil {
		return PairResult{}, err
	}
	nextA, err := c.transition(a, now)
	if err != nil {
		return PairResult{}, err
	}
	if err := persistLeaseChange(ctx, tx, x, nextX); err != nil {
		return PairResult{}, err
	}
	if err := persistLeaseChange(ctx, tx, a, nextA); err != nil {
		return PairResult{}, err
	}
	// Revoke only this pair's decisions. A resume needs a fresh device
	// authorization with the new lease version and delivery proof.
	grants, err := ActiveAWGPeerGrants(ctx, tx, c.UserID)
	if err != nil {
		return PairResult{}, err
	}
	for _, g := range grants {
		if g.LeaseID != other {
			continue
		}
		if c.Action != "pausePair" {
			return PairResult{}, ErrLeaseConflict
		}
		g.Revoked = true
		if err := SaveAWGPeerGrant(ctx, tx, g, g.Version); err != nil {
			return PairResult{}, err
		}
	}
	node, err := uuid.Parse(x.resource.NodeID)
	if err != nil || node == uuid.Nil || node.String() != x.resource.NodeID {
		return PairResult{}, ErrLeaseConflict
	}
	return PairResult{LeaseVersion: int64(nextX.Version), AWGLeaseID: other, ExitNodeID: node}, nil
}
