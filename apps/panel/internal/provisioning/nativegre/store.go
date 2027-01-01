package nativegre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ErrLinkBusy means a different worker holds this link. The caller can
// reschedule without occupying a connection waiting for the other worker.
var ErrLinkBusy = errors.New("native GRE link is busy")

// errAWGBindingStale is an internal marker. It lets the AWG sweep distinguish
// stale panel provenance from a broken journal and withdraw the already
// installed route through the ordinary revoke path.
var errAWGBindingStale = errors.New("native GRE AWG binding is stale")

type PostgresStore struct {
	pool    *pgxpool.Pool
	binding *AWGBinding
}

var _ Store = (*PostgresStore)(nil)

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

type postgresJournal struct {
	conn    *pgx.Conn
	q       *sqlcgen.Queries
	linkID  uuid.UUID
	binding *AWGBinding
}

// WithLink pins a PostgreSQL session. Each journal operation is autocommitted.
// If lock acquisition or release is ambiguous, discard the session rather
// than return it to the pool with a potentially held lock.
func (s *PostgresStore) WithLink(ctx context.Context, linkID uuid.UUID, run func(Journal) error) error {
	if run == nil {
		return wire.ErrNativeGREInvalid
	}
	return s.withLink(ctx, linkID, func(j postgresJournal) error { return run(j) })
}

func (s *PostgresStore) withLink(ctx context.Context, linkID uuid.UUID, run func(postgresJournal) error) (err error) {
	if linkID == uuid.Nil || run == nil || s == nil || s.pool == nil {
		return wire.ErrNativeGREInvalid
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire native GRE lock session: %w", err)
	}
	q := sqlcgen.New(conn.Conn())
	locked, err := q.TryLockNativeGRE(ctx, linkID)
	if err != nil {
		return errors.Join(fmt.Errorf("lock native GRE link: %w", err), discardLockSession(ctx, conn))
	}
	if !locked {
		conn.Release()
		return ErrLinkBusy
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		unlocked, unlockErr := q.UnlockNativeGRE(unlockCtx, linkID)
		if unlockErr == nil && unlocked {
			conn.Release()
			return
		}
		if unlockErr == nil {
			unlockErr = errors.New("session did not hold the link lock")
		}
		err = errors.Join(err, fmt.Errorf("unlock native GRE link: %w", unlockErr), discardLockSession(ctx, conn))
	}()
	if err := run(postgresJournal{conn: conn.Conn(), q: q, linkID: linkID, binding: s.binding}); err != nil {
		return fmt.Errorf("native GRE link operation: %w", err)
	}
	return nil
}

func discardLockSession(ctx context.Context, conn *pgxpool.Conn) error {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := conn.Hijack().Close(closeCtx); err != nil {
		return fmt.Errorf("close native GRE lock session: %w", err)
	}
	return nil
}

// RecoverableLinks lists interrupted attempts and active leases at expiry.
// Call Coordinator.Recover for each link, which rechecks under the lock.
func (s *PostgresStore) RecoverableLinks(ctx context.Context, now time.Time, limit int32) ([]uuid.UUID, error) {
	page, err := s.recoveryBatch(ctx, now, RecoveryCandidate{}, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(page))
	for _, candidate := range page {
		ids = append(ids, candidate.LinkID)
	}
	return ids, nil
}

func (s *PostgresStore) recoveryBatch(ctx context.Context, now time.Time, after RecoveryCandidate, limit int32) ([]RecoveryCandidate, error) {
	if s == nil || s.pool == nil || now.IsZero() || limit < 1 || limit > 1000 {
		return nil, wire.ErrNativeGREInvalid
	}
	rows, err := sqlcgen.New(s.pool).ListNativeGRERecovery(ctx, sqlcgen.ListNativeGRERecoveryParams{
		AsOf: now, AfterLink: after.LinkID, AfterUntil: after.ValidUntil, BatchSize: limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list recoverable native GRE links: %w", err)
	}
	page := make([]RecoveryCandidate, 0, len(rows))
	for _, row := range rows {
		page = append(page, RecoveryCandidate{LinkID: row.LinkID, ValidUntil: row.ValidUntil})
	}
	return page, nil
}

func (j postgresJournal) Load(ctx context.Context) (Record, bool, error) {
	row, err := j.q.ReadNativeGRERecord(ctx, j.linkID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read native GRE journal: %w", err)
	}
	r, err := decodeJournalPlan(row)
	if err == nil && j.binding != nil && j.binding.Revision == r.Plan.Revision && r.Status == Active {
		// The wire digest covers addresses, not the entitlement backing them.
		// A retry may refer to a newer roster, never to a different lease.
		stored, readErr := j.readAWG(ctx, r)
		if readErr != nil {
			return Record{}, false, readErr
		}
		want := *j.binding
		want.DeliveryRevision = stored.DeliveryRevision
		if !sameAWGBinding(stored, want) {
			return Record{}, false, errors.Join(ErrStaleRevision, errAWGBindingStale)
		}
	}
	return r, err == nil, err
}

func decodeJournalPlan(row sqlcgen.PanelNativeGreJournal) (Record, error) {
	r := Record{PlanSHA256: row.PlanSha256, Status: Status(row.Status), EntryRevoked: row.EntryRevoked, ExitRevoked: row.ExitRevoked}
	if err := json.Unmarshal(row.Plan, &r.Plan); err != nil {
		return Record{}, fmt.Errorf("decode native GRE plan: %w", err)
	}
	if r.Plan.LinkID != row.LinkID || revisionNumber(r.Plan.Revision) != uint64(row.Revision) ||
		!r.Plan.ValidUntil.Truncate(time.Microsecond).Equal(row.ValidUntil) {
		return Record{}, ErrStaleRevision
	}
	if err := verifyStoredDigest(r); err != nil {
		return Record{}, err
	}
	if r.Status == Active {
		if err := json.Unmarshal(row.EntryProbe, &r.EntryProbe); err != nil {
			return Record{}, fmt.Errorf("decode native GRE entry probe: %w", err)
		}
		if err := json.Unmarshal(row.ExitProbe, &r.ExitProbe); err != nil {
			return Record{}, fmt.Errorf("decode native GRE exit probe: %w", err)
		}
	}
	return r, nil
}

func (j postgresJournal) Save(ctx context.Context, r Record) error {
	revision := revisionNumber(r.Plan.Revision)
	if r.Plan.LinkID != j.linkID || revision == 0 || r.Plan.ValidUntil.IsZero() {
		return wire.ErrNativeGREInvalid
	}
	if err := verifyStoredDigest(r); err != nil {
		return err
	}
	plan, err := json.Marshal(r.Plan)
	if err != nil {
		return fmt.Errorf("encode native GRE plan: %w", err)
	}
	var entry, exit []byte
	if r.Status == Active {
		entry, err = json.Marshal(r.EntryProbe)
		if err != nil {
			return fmt.Errorf("encode native GRE entry probe: %w", err)
		}
		exit, err = json.Marshal(r.ExitProbe)
		if err != nil {
			return fmt.Errorf("encode native GRE exit probe: %w", err)
		}
	}
	count, err := j.q.SaveNativeGRERecord(ctx, sqlcgen.SaveNativeGRERecordParams{
		LinkID: j.linkID, Revision: int64(revision), PlanSha256: r.PlanSHA256, Plan: plan,
		ValidUntil: r.Plan.ValidUntil.Truncate(time.Microsecond), Status: string(r.Status),
		EntryProbe: entry, ExitProbe: exit, EntryRevoked: r.EntryRevoked, ExitRevoked: r.ExitRevoked,
	})
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "dedicated_node_native_gre_conflict" {
			return wire.ErrNativeGREConflict
		}
		return fmt.Errorf("save native GRE journal: %w", err)
	}
	if count != 1 {
		return ErrStaleRevision
	}
	return nil
}

func verifyStoredDigest(r Record) error {
	digest, err := r.Plan.Digest()
	if err != nil {
		return fmt.Errorf("digest stored native GRE plan: %w", err)
	}
	if digest != r.PlanSHA256 {
		return ErrStaleRevision
	}
	return nil
}

// Reserve serializes claims on the approved pair and both nodes, including links from
// different pairs that share a node. The outer session still owns the link
// lock. No inspection RPC runs inside this short database transaction.
func (j postgresJournal) Reserve(ctx context.Context, record Record, approval Admission, now func() time.Time) error {
	plan := record.Plan
	if record.Status != Applying || record.EntryRevoked || record.ExitRevoked || plan.LinkID != j.linkID || plan.PairID == uuid.Nil ||
		plan.Entry.NodeID == uuid.Nil || plan.Exit.NodeID == uuid.Nil || plan.Entry.NodeID == plan.Exit.NodeID || now == nil {
		return wire.ErrNativeGREInvalid
	}
	const lockBudget = 5 * time.Second
	ctx, cancel := context.WithTimeout(ctx, lockBudget)
	defer cancel()
	tx, err := j.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin native GRE resource reservation: %w", err)
	}
	defer func() {
		rollbackCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), lockBudget)
		defer stop()
		_ = tx.Rollback(rollbackCtx)
	}()

	q := sqlcgen.New(tx)
	// A change of both endpoints can leave no common node lock. Lock the
	// pair first, then take node locks in UUID order for cross-pair claims.
	if err := q.LockNativeGREAllocationPair(ctx, plan.PairID); err != nil {
		return fmt.Errorf("lock native GRE allocation pair: %w", err)
	}
	if j.binding != nil {
		if err := CheckPairApproval(ctx, tx, approval.Pair, j.binding.PairVersion); err != nil {
			return err
		}
	}
	nodes := []uuid.UUID{plan.Entry.NodeID, plan.Exit.NodeID}
	slices.SortFunc(nodes, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for _, node := range nodes {
		if err := q.LockNativeGREAllocationNode(ctx, node); err != nil {
			return fmt.Errorf("lock native GRE allocation node: %w", err)
		}
	}
	// At Read Committed this statement sees reservations committed by a
	// previous holder while this transaction waited for the pair or nodes.
	rows, err := q.ListNativeGREAllocationClaims(ctx, sqlcgen.ListNativeGREAllocationClaimsParams{
		LinkID: j.linkID, PairID: plan.PairID, FirstNode: nodes[0].String(), SecondNode: nodes[1].String(),
	})
	if err != nil {
		return fmt.Errorf("load occupied native GRE resources: %w", err)
	}
	var samePair []Record
	resources := slices.Clone(approval.Resources)
	for _, row := range rows {
		incumbent, err := decodeJournalPlan(row)
		if err != nil {
			return fmt.Errorf("read native GRE allocation claim: %w", err)
		}
		if incumbent.Plan.PairID == plan.PairID || incumbent.Plan.LinkID == plan.LinkID {
			samePair = append(samePair, incumbent)
			continue
		}
		if err := mergeOtherPairClaims(resources, incumbent); err != nil {
			return err
		}
	}
	if err := ValidatePairPlan(approval.Pair, resources, samePair, plan, now()); err != nil {
		return err
	}
	reservation := postgresJournal{q: q, linkID: j.linkID}
	if err := reservation.Save(ctx, record); err != nil {
		return err
	}
	if j.binding != nil {
		if err := j.bindAWG(ctx, q, record); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit native GRE resource reservation: %w", err)
	}
	return nil
}

// AWGBinding is panel-only provenance, never sent to GRE agents. Persist it
// with the reservation, before the first prepare. A crash cannot leave an
// active route whose owner and receipt are known only to the issuing worker.
type AWGBinding struct {
	Revision                                string
	OwnerID, DeviceID, ProfileID, BindingID uuid.UUID
	DeviceRevision, DeliveryRevision        int64
	GrantVersion, PairVersion               int64
	ProductID, LeaseID                      uuid.UUID
	LeaseVersion                            int64
}

func (b AWGBinding) valid(revision string) bool {
	return b.Revision == revision && b.OwnerID != uuid.Nil && b.DeviceID != uuid.Nil &&
		b.ProfileID != uuid.Nil && b.BindingID != uuid.Nil && b.ProductID != uuid.Nil &&
		b.LeaseID != uuid.Nil && b.DeviceRevision > 0 && b.DeliveryRevision > 0 && b.PairVersion > 0 && b.GrantVersion > 0 && b.LeaseVersion > 0
}

func sameAWGBinding(stored, want AWGBinding) bool {
	return stored.Revision == want.Revision && stored.OwnerID == want.OwnerID &&
		stored.DeviceID == want.DeviceID && stored.ProfileID == want.ProfileID &&
		stored.BindingID == want.BindingID && stored.DeviceRevision == want.DeviceRevision &&
		stored.DeliveryRevision == want.DeliveryRevision && stored.PairVersion == want.PairVersion && stored.GrantVersion == want.GrantVersion &&
		stored.ProductID == want.ProductID && stored.LeaseID == want.LeaseID &&
		stored.LeaseVersion == want.LeaseVersion
}

func NewAWGStore(pool *pgxpool.Pool, binding AWGBinding) *PostgresStore {
	return &PostgresStore{pool: pool, binding: &binding}
}

func (j postgresJournal) bindAWG(ctx context.Context, q *sqlcgen.Queries, r Record) error {
	if !j.binding.valid(r.Plan.Revision) || len(r.Plan.Policies) != 1 {
		return wire.ErrNativeGREInvalid
	}
	data, err := json.Marshal(j.binding)
	if err != nil {
		return fmt.Errorf("encode GRE peer binding: %w", err)
	}
	n, err := q.BindNativeGREAWG(ctx, sqlcgen.BindNativeGREAWGParams{
		LinkID: j.linkID, Revision: int64(revisionNumber(r.Plan.Revision)), Proof: data,
	})
	if err != nil {
		return fmt.Errorf("record GRE peer binding: %w", err)
	}
	if n != 1 {
		return ErrStaleRevision
	}
	return nil
}

func (j postgresJournal) readAWG(ctx context.Context, r Record) (AWGBinding, error) {
	row, err := j.q.ReadNativeGREAWG(ctx, j.linkID)
	if err != nil {
		return AWGBinding{}, fmt.Errorf("read GRE peer binding: %w", err)
	}
	var b AWGBinding
	if row.Revision != int64(revisionNumber(r.Plan.Revision)) || json.Unmarshal(row.Proof, &b) != nil || !b.valid(r.Plan.Revision) {
		return AWGBinding{}, errors.Join(ErrStaleRevision, errAWGBindingStale)
	}
	return b, nil
}

// AWGLeaseRetired checks all non-retired claims at the exit, including
// partial installs and withdrawals. Expiry or a revoked grant alone does
// not prove that both endpoints acknowledged the withdrawal.
func AWGLeaseRetired(ctx context.Context, tx pgx.Tx, exit, lease uuid.UUID) (bool, error) {
	if tx == nil || exit == uuid.Nil || lease == uuid.Nil {
		return false, wire.ErrNativeGREInvalid
	}
	q := sqlcgen.New(tx)
	rows, err := q.ListNativeGREAllocationClaims(ctx, sqlcgen.ListNativeGREAllocationClaimsParams{
		FirstNode: exit.String(), SecondNode: exit.String(),
	})
	if err != nil {
		return false, fmt.Errorf("read pending AWG routes: %w", err)
	}
	for _, row := range rows {
		record, err := decodeJournalPlan(row)
		if err != nil {
			return false, err
		}
		if record.Plan.Exit.NodeID != exit {
			continue
		}
		b, err := (postgresJournal{q: q, linkID: record.Plan.LinkID}).readAWG(ctx, record)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		} // Not an AWG route.
		if err != nil {
			return false, err
		}
		if b.LeaseID == lease {
			return false, nil
		}
	}
	return true, nil
}

// AWGGuard has no install operation. It reloads the latest record under the
// link lock, so a candidate from an earlier scan cannot revoke by old revision.
type AWGGuard struct {
	*PostgresStore
	Check func(context.Context, pgx.Tx, wire.NativeGREPlan, AWGBinding) bool
	Agent awgRouteAgent
}

func (g AWGGuard) ListActiveAWG(ctx context.Context, after uuid.UUID, limit int32) ([]uuid.UUID, error) {
	ids, err := sqlcgen.New(g.pool).ListActiveNativeGREAWG(ctx, sqlcgen.ListActiveNativeGREAWGParams{AfterLink: after, BatchSize: limit})
	if err != nil {
		return nil, fmt.Errorf("list active AWG links: %w", err)
	}
	return ids, nil
}

func (g AWGGuard) CheckActiveAWG(ctx context.Context, link uuid.UUID) error {
	if g.Check == nil {
		return wire.ErrNativeGREInvalid
	}
	return g.withLink(ctx, link, func(j postgresJournal) error {
		// Read the committed record independently of any supplied new
		// binding. An obsolete proof must still permit scoped withdrawal.
		j.binding = nil
		r, found, err := j.Load(ctx)
		if err != nil || !found || r.Status != Active {
			return err
		}
		binding, err := j.readAWG(ctx, r)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} // a non-AWG link
		if err != nil && !errors.Is(err, errAWGBindingStale) {
			return err
		}
		var keep bool
		if err == nil && time.Now().Before(r.Plan.ValidUntil) {
			err = pgx.BeginTxFunc(ctx, j.conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				keep = g.Check(ctx, tx, r.Plan, binding)
				return nil
			})
			if err != nil {
				return fmt.Errorf("read GRE peer authority: %w", err)
			}
		}
		// No SQL transaction spans RPC. Use this session for registered
		// node lookup even when the scheduler pool has a single connection.
		agent := g.Agent
		if agent == nil {
			transport, closeAgents := registeredRevoker(j)
			defer closeAgents()
			agent = transport
		}
		if keep && time.Now().Before(r.Plan.ValidUntil) {
			closed, checkErr := awgRouteClosed(ctx, agent, r, time.Now)
			if !closed && time.Now().Before(r.Plan.ValidUntil) {
				return checkErr
			}
		}
		return withdraw(ctx, j, &r, agent)
	})
}

// CheckAWGPair keeps older journal entries authoritative across upgrades,
// including links withdrawn before per-device operator grants existed.
func CheckAWGPair(ctx context.Context, tx pgx.Tx, link, entry, exit uuid.UUID) error {
	row, err := sqlcgen.New(tx).ReadNativeGRERecord(ctx, link)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read AWG pair: %w", err)
	}
	r, err := decodeJournalPlan(row)
	if err != nil {
		return err
	}
	if r.Plan.Entry.NodeID != entry || r.Plan.Exit.NodeID != exit {
		return ErrStaleRevision
	}
	return nil
}

func ReadPairApproval(ctx context.Context, tx pgx.Tx, id uuid.UUID) (wire.NativeGREPair, int64, error) {
	p := wire.NativeGREPair{ID: id}
	row, err := sqlcgen.New(tx).ReadNativeGREPair(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, 0, nil
	}
	if err != nil {
		return p, 0, fmt.Errorf("read native GRE pair: %w", err)
	}
	p.Approved = row.Approved
	p.Entry.NodeID, p.Exit.NodeID = row.EntryNodeID, row.ExitNodeID
	entry, e1 := netip.ParseAddr(row.EntryOuter)
	exit, e2 := netip.ParseAddr(row.ExitOuter)
	if e1 != nil || e2 != nil || !entry.Is4() || !exit.Is4() || !entry.IsGlobalUnicast() || !exit.IsGlobalUnicast() || entry == exit || row.Version <= 0 {
		return wire.NativeGREPair{}, 0, wire.ErrNativeGREInvalid
	}
	p.Entry.Outer, p.Exit.Outer = entry, exit
	return p, row.Version, nil
}

func CheckPairApproval(ctx context.Context, tx pgx.Tx, want wire.NativeGREPair, version int64) error {
	p, v, err := ReadPairApproval(ctx, tx, want.ID)
	if err != nil {
		return err
	}
	if !p.Approved || p != want || v != version {
		return ErrStaleRevision
	}
	return nil
}

// DecidePair serializes with resource reservation. The same directed endpoints
// retain one identity even across revocation and subsequent reapproval.
func DecidePair(ctx context.Context, tx pgx.Tx, p wire.NativeGREPair, expected int64) error {
	q := sqlcgen.New(tx)
	if err := q.LockNativeGREAllocationPair(ctx, p.ID); err != nil {
		return fmt.Errorf("lock native GRE decision: %w", err)
	}
	current, v, err := ReadPairApproval(ctx, tx, p.ID)
	if err != nil {
		return err
	}
	if v != expected || p.Approved == current.Approved || (v > 0 && p.Approved && (p.Entry != current.Entry || p.Exit != current.Exit)) {
		return ErrStaleRevision
	}
	var n int64
	if v == 0 {
		n, err = q.CreateNativeGREPair(ctx, sqlcgen.CreateNativeGREPairParams{PairID: p.ID, EntryNodeID: p.Entry.NodeID, ExitNodeID: p.Exit.NodeID, EntryOuter: p.Entry.Outer.String(), ExitOuter: p.Exit.Outer.String()})
	} else {
		n, err = q.SetNativeGREPairApproval(ctx, sqlcgen.SetNativeGREPairApprovalParams{PairID: p.ID, Expected: v, Approved: p.Approved, EntryNodeID: current.Entry.NodeID, ExitNodeID: current.Exit.NodeID, EntryOuter: current.Entry.Outer.String(), ExitOuter: current.Exit.Outer.String()})
	}
	if err != nil {
		return fmt.Errorf("save native GRE decision: %w", err)
	}
	if n != 1 {
		return ErrStaleRevision
	}
	return nil
}

// RotatePair changes outer addresses only after the old path is fully
// withdrawn. The pair remains revoked until another explicit decision.
func RotatePair(ctx context.Context, tx pgx.Tx, p wire.NativeGREPair, expected int64) error {
	if p.Approved || expected <= 0 {
		return ErrStaleRevision
	}
	q := sqlcgen.New(tx)
	if err := q.LockNativeGREAllocationPair(ctx, p.ID); err != nil {
		return fmt.Errorf("lock native GRE rotation: %w", err)
	}
	n, err := q.RotateNativeGREPair(ctx, sqlcgen.RotateNativeGREPairParams{
		PairID: p.ID, Expected: expected, EntryNodeID: p.Entry.NodeID, ExitNodeID: p.Exit.NodeID,
		EntryOuter: p.Entry.Outer.String(), ExitOuter: p.Exit.Outer.String(),
	})
	if err != nil {
		return fmt.Errorf("rotate native GRE addresses: %w", err)
	}
	if n != 1 {
		return ErrStaleRevision
	}
	return nil
}
