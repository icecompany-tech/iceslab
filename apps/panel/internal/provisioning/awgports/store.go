package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrChanged = errors.New("AWG port authority or reservation changed")

// Read exposes only the lifecycle of the exact device's reservation.
func Read(ctx context.Context, tx pgx.Tx, device, id uuid.UUID) (Status, error) {
	row, err := sqlcgen.New(tx).ReadAWGPort(ctx, sqlcgen.ReadAWGPortParams{ID: id, DeviceID: device})
	if err != nil {
		return Status{}, fmt.Errorf("read AWG port: %w", err)
	}
	return Status{Version: row.Revision, Status: row.Phase}, nil
}

// Authority rechecks the full grant and the route against the current
// inventory after the database has locked their owners. Never use a caller
// supplied IP address to construct this proof.
type Authority func(context.Context, pgx.Tx, time.Time) (Proof, error)

func Reserve(ctx context.Context, tx pgx.Tx, r Request, link, pair uuid.UUID, authorize Authority) (Status, bool, error) {
	if !r.Valid() || authorize == nil || link == uuid.Nil || pair == uuid.Nil {
		return Status{}, false, ErrChanged
	}
	q := sqlcgen.New(tx)
	proof, err := checkPortAuthority(ctx, tx, q, r, link, pair, authorize)
	if err != nil {
		return Status{}, false, err
	}
	arg, err := reservationParams(r, proof)
	if err != nil {
		return Status{}, false, err
	}
	revision, err := q.ReserveAWGPort(ctx, arg)
	inserted := !errors.Is(err, pgx.ErrNoRows)
	if !inserted {
		revision, err = q.ReplayAWGPort(ctx, sqlcgen.ReplayAWGPortParams(arg))
	}
	if err != nil {
		return Status{}, false, fmt.Errorf("reserve AWG port: %w", err)
	}
	if !hasPreparationTime(proof) {
		return Status{}, false, ErrChanged
	}
	return Status{Version: revision, Status: "reserved"}, inserted, nil
}

// ReadPreparation loads the saved identity for lock discovery. Call
// CheckPreparation in the same transaction before using either value.
func ReadPreparation(ctx context.Context, tx pgx.Tx, device, id uuid.UUID, expected int64) (Request, Proof, error) {
	if tx == nil || device == uuid.Nil || id == uuid.Nil || expected <= 0 {
		return Request{}, Proof{}, ErrChanged
	}
	data, err := sqlcgen.New(tx).ReadAWGPortPreparation(ctx, sqlcgen.ReadAWGPortPreparationParams{ID: id, DeviceID: device, Expected: expected})
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, Proof{}, ErrChanged
	}
	if err != nil {
		return Request{}, Proof{}, fmt.Errorf("read AWG port preparation: %w", err)
	}
	var saved struct {
		Request Request
		Proof   Proof
	}
	if json.Unmarshal(data, &saved) != nil || !saved.Request.Valid() || saved.Request.ID != id || saved.Request.DeviceID != device {
		return Request{}, Proof{}, ErrChanged
	}
	return saved.Request, saved.Proof, nil
}

// CheckPreparation confirms current authority and locks the exact reserved row
// without altering it. The caller must hold the device access locks.
func CheckPreparation(ctx context.Context, tx pgx.Tx, r Request, saved Proof, expected int64, authorize Authority) error {
	if tx == nil || !r.Valid() || authorize == nil || expected <= 0 || saved.LinkID == uuid.Nil || saved.PairID == uuid.Nil {
		return ErrChanged
	}
	q := sqlcgen.New(tx)
	proof, err := checkPortAuthority(ctx, tx, q, r, saved.LinkID, saved.PairID, authorize)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}
	if err != nil {
		return err
	}
	if proof != saved || !hasPreparationTime(proof) {
		return ErrChanged
	}
	arg, err := reservationParams(r, proof)
	if err != nil {
		return err
	}
	// The same equality check as reserve replay includes the immutable
	// range, addresses, and JSON proof, and fences a concurrent withdrawal.
	revision, err := q.ReplayAWGPort(ctx, sqlcgen.ReplayAWGPortParams(arg))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}
	if err != nil {
		return fmt.Errorf("lock AWG port preparation: %w", err)
	}
	if revision != expected || !hasPreparationTime(proof) {
		return ErrChanged
	}
	return nil
}

func hasPreparationTime(proof Proof) bool {
	return time.Now().Add(500 * time.Millisecond).Before(proof.RouteDeadline)
}

func checkPortAuthority(ctx context.Context, tx pgx.Tx, q *sqlcgen.Queries, r Request, link, pair uuid.UUID, authorize Authority) (Proof, error) {
	locked, err := q.LockAWGPortAuthority(ctx, sqlcgen.LockAWGPortAuthorityParams{LinkID: link, PairID: pair, DeviceID: r.DeviceID, GrantVersion: r.GrantVersion, DeliveryRevision: r.DeliveryRevision, RouteRevision: r.RouteRevision})
	if err != nil {
		return Proof{}, fmt.Errorf("lock AWG port: %w", err)
	}
	now := time.Now().UTC()
	if !r.servicesFree(locked.Address, locked.Cores, locked.ChainStatus, locked.ChainExpected, now) {
		return Proof{}, ErrChanged
	}
	busy, err := q.CheckAWGPortListeners(ctx, sqlcgen.CheckAWGPortListenersParams{NodeID: locked.ExitNodeID, Transport: r.Transport, FirstPort: r.First, LastPort: r.Last})
	if err != nil {
		return Proof{}, fmt.Errorf("check AWG port: %w", err)
	}
	if busy {
		return Proof{}, ErrChanged
	}
	proof, err := authorize(ctx, tx, now)
	if err != nil {
		return Proof{}, fmt.Errorf("check AWG authority: %w", err)
	}
	if proof.LinkID != link || proof.PairID != pair || proof.PublicIP.String() != locked.PublicIp || proof.AddressID.String() != locked.CandidateID ||
		proof.ExitNodeID != locked.ExitNodeID || proof.LeaseID != locked.LeaseID || !proof.PeerIP.Is4() || !proof.PublicIP.Is4() || !proof.LocalIP.Is4() {
		return Proof{}, ErrChanged
	}
	return proof, nil
}

func reservationParams(r Request, proof Proof) (sqlcgen.ReserveAWGPortParams, error) {
	data, err := json.Marshal(struct {
		Request Request
		Proof   Proof
	}{r, proof})
	if err != nil {
		return sqlcgen.ReserveAWGPortParams{}, fmt.Errorf("encode AWG port: %w", err)
	}
	return sqlcgen.ReserveAWGPortParams{
		ID: r.ID, DeviceID: r.DeviceID, LeaseID: proof.LeaseID, ExitNodeID: proof.ExitNodeID,
		PublicAddr: proof.PublicIP.String(), LocalAddr: proof.LocalIP.String(), Transport: r.Transport,
		FirstPort: r.First, LastPort: r.Last, PeerFirst: r.PeerFirst, Proof: data,
	}, nil
}

// Withdraw can release an unsent reservation in the same transaction. Once
// an application was attempted, only verified cleanup may release the range.
func Withdraw(ctx context.Context, tx pgx.Tx, device, id uuid.UUID, expected int64) (Status, error) {
	q := sqlcgen.New(tx)
	v, err := q.WithdrawAWGPort(ctx, sqlcgen.WithdrawAWGPortParams{ID: id, DeviceID: device, Expected: expected})
	if err != nil {
		return Status{}, fmt.Errorf("withdraw AWG port: %w", err)
	}
	if v != 2 {
		return Status{Version: v, Status: "withdrawing"}, nil
	}
	v, err = q.ReleaseUnsentAWGPort(ctx, sqlcgen.ReleaseUnsentAWGPortParams{ID: id, DeviceID: device})
	if err != nil {
		return Status{}, fmt.Errorf("release unsent AWG port: %w", err)
	}
	return Status{Version: v, Status: "released"}, nil
}

// ReadApplication never reconstructs missing evidence. Revoke and release
// deliberately make the installation undiscoverable here.
func ReadApplication(ctx context.Context, tx pgx.Tx, device, id uuid.UUID) (Application, error) {
	if tx == nil || device == uuid.Nil || id == uuid.Nil {
		return Application{}, ErrChanged
	}
	row, err := sqlcgen.New(tx).ReadAWGPortApplication(ctx, sqlcgen.ReadAWGPortApplicationParams{ID: id, Device: device})
	if errors.Is(err, pgx.ErrNoRows) {
		return Application{}, ErrChanged
	}
	if err != nil {
		return Application{}, fmt.Errorf("read AWG port application: %w", err)
	}
	return decodeApplication(row.Proof, id, device, row.Installation, row.Generation, row.RouteDigest, row.Intent, row.LeafSha256)
}

// CheckAuthority requires the caller's device access locks. Run in separate
// transactions before any observation and again before publishing it.
func (a Application) CheckAuthority(ctx context.Context, tx pgx.Tx, authorize Authority) error {
	if tx == nil || authorize == nil {
		return ErrChanged
	}
	proof, err := checkPortAuthority(ctx, tx, sqlcgen.New(tx), a.Request, a.Proof.LinkID, a.Proof.PairID, authorize)
	if err != nil {
		return err
	}
	if proof != a.Proof || !hasPreparationTime(proof) {
		return ErrChanged
	}
	return nil
}

// Confirm holds the authority locks through the final compare-and-set. The
// caller must also verify the exact pinned exit in this transaction.
func (a Application) Confirm(ctx context.Context, tx pgx.Tx, o Observation, authorize Authority) error {
	if o.application != a || o.digest == [32]byte{} || o.nonce == uuid.Nil || ctx.Err() != nil {
		return ErrChanged
	}
	if err := a.CheckAuthority(ctx, tx, authorize); err != nil {
		return err
	}
	saved, err := a.saved()
	if err != nil {
		return err
	}
	v, err := sqlcgen.New(tx).ConfirmAWGPortActivation(ctx, sqlcgen.ConfirmAWGPortActivationParams{Nonce: o.nonce, Transcript: o.digest[:], ID: a.Request.ID, Device: a.Request.DeviceID, Node: a.Proof.ExitNodeID, Saved: saved, Installation: a.Installation, Generation: a.Generation, RouteDigest: a.RouteDigest, IntentHash: a.Intent[:], LeafHash: a.Leaf[:]})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}
	if err != nil {
		return fmt.Errorf("confirm AWG port activation: %w", err)
	}
	if v != 3 || !hasPreparationTime(a.Proof) || ctx.Err() != nil {
		return ErrChanged
	}
	return nil
}

func (p Publication) holdArmSession(ctx context.Context, tx pgx.Tx, intent [32]byte) error {
	keys, err := p.armKeys(intent)
	if err != nil {
		return err
	}
	q := sqlcgen.New(tx)
	for _, key := range []int64{keys.FirstKey, keys.SecondKey} {
		if ok, e := q.LockAWGPortArm(ctx, key); e != nil || !ok {
			return ErrChanged
		}
	}
	return nil
}

// CheckArmSession runs last in a fresh lookup transaction. Before the
// create-only intent is committed, the exit can only stage a closed plan.
// Once pinned, even an otherwise valid grant needs a live issuing transaction.
// A successful check describes this instant only, not future kernel execution.
func (p Publication) CheckArmSession(ctx context.Context, tx pgx.Tx) error {
	if tx == nil || p.Installation == uuid.Nil {
		return ErrChanged
	}
	q := sqlcgen.New(tx)
	intent, e := q.ReadAWGPortArmIntent(ctx, sqlcgen.ReadAWGPortArmIntentParams{Reservation: p.Request.ID, Installation: p.Installation})
	if e != nil {
		return ErrChanged
	}
	if len(intent) == 0 {
		return nil
	}
	if len(intent) != 32 {
		return ErrChanged
	}
	keys, e := p.armKeys([32]byte(intent))
	if e != nil {
		return e
	}
	if ok, err := q.HasAWGPortArm(ctx, keys); err != nil || !ok {
		return ErrChanged
	}
	return nil
}

// WithdrawAbandoned recovers interrupted dispatches without ever issuing
// PREPARE or ARM. Only a verified cleanup receipt can release their slots.
func WithdrawAbandoned(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	if pool == nil {
		return 0, ErrChanged
	}
	n, err := sqlcgen.New(pool).WithdrawAbandonedAWGPorts(ctx)
	if err != nil {
		return n, fmt.Errorf("withdraw abandoned AWG ports: %w", err)
	}
	return n, nil
}

// ClaimCleanup schedules a later retry before returning a single due row.
// Release removes the queue entry in the same transaction as the receipt.
func ClaimCleanup(ctx context.Context, pool *pgxpool.Pool) (CleanupTarget, bool, error) {
	if pool == nil {
		return CleanupTarget{}, false, ErrChanged
	}
	row, err := sqlcgen.New(pool).ClaimAWGPortCleanup(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return CleanupTarget{}, false, nil
	}
	if err != nil {
		return CleanupTarget{}, false, fmt.Errorf("claim AWG port cleanup: %w", err)
	}
	return CleanupTarget{DeviceID: row.DeviceID, ReservationID: row.ReservationID, Revision: row.Revision}, true, nil
}

func (p Publication) LockDispatch(ctx context.Context, tx pgx.Tx, intent [32]byte) ([32]byte, error) {
	var zero [32]byte
	proof, err := p.saved()
	if tx == nil || err != nil || !hasPreparationTime(p.Proof) {
		return zero, ErrChanged
	}
	row, e := sqlcgen.New(tx).LockAWGPortDispatch(ctx, sqlcgen.LockAWGPortDispatchParams{
		ID: p.Request.ID, Device: p.Request.DeviceID, Node: p.Proof.ExitNodeID, Saved: proof,
		Installation: p.Installation, Generation: p.Generation, RouteDigest: p.RouteDigest,
	})
	if e != nil {
		return zero, fmt.Errorf("lock AWG port dispatch: %w", e)
	}
	if len(row.LeafSha256) != 32 || [32]byte(row.LeafSha256) == zero {
		return zero, ErrChanged
	}
	if intent == zero && row.Intent != nil || intent != zero && (len(row.Intent) != 32 || [32]byte(row.Intent) != intent) {
		return zero, ErrChanged
	}
	if intent != zero && p.holdArmSession(ctx, tx, intent) != nil {
		return zero, ErrChanged
	}
	return [32]byte(row.LeafSha256), nil
}

// CheckLookupSchema exercises the same query as the listener without
// selecting a valid reservation or relying on any enrolled exit.
func CheckLookupSchema(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return ErrChanged
	}
	_, e := sqlcgen.New(pool).ReadAWGPortLookup(ctx, sqlcgen.ReadAWGPortLookupParams{})
	if !errors.Is(e, pgx.ErrNoRows) {
		return ErrChanged
	}
	return nil
}

// LookupDispatch authenticates the exit against its current certificate pin.
// The caller must recheck policy and route in this same repeatable-read snapshot.
func LookupDispatch(ctx context.Context, tx pgx.Tx, id, node, generation uuid.UUID, leaf [32]byte) (Publication, time.Time, error) {
	if tx == nil || leaf == ([32]byte{}) || id == uuid.Nil || node == uuid.Nil || generation == uuid.Nil {
		return Publication{}, time.Time{}, ErrChanged
	}
	row, err := sqlcgen.New(tx).ReadAWGPortLookup(ctx, sqlcgen.ReadAWGPortLookupParams{ID: id, Node: node, Generation: generation, Leaf: leaf[:]})
	var saved struct {
		Request Request
		Proof   Proof
	}
	if err != nil || json.Unmarshal(row.Proof, &saved) != nil {
		return Publication{}, time.Time{}, ErrChanged
	}
	r, b := saved.Request, saved.Proof
	p := Publication{Request: r, Proof: b, Generation: generation, Installation: row.Installation, RouteDigest: row.RouteDigest}
	if _, err = p.saved(); err != nil || !hasPreparationTime(b) || r.ID != id || r.DeviceID != row.DeviceID || b.ExitNodeID != node || b.LeaseID != row.LeaseID ||
		r.Transport != row.Transport || r.First != row.FirstPort || r.Last != row.LastPort || r.PeerFirst != row.PeerFirst ||
		b.LocalIP.String() != row.LocalAddr || b.PublicIP.String() != row.PublicAddr || b.RouteDeadline.After(row.ExpiresAt) {
		return Publication{}, time.Time{}, ErrChanged
	}
	return p, row.ExpiresAt.UTC(), nil
}

// Dispatch runs inside the preparation transaction while all authority
// locks are held. Commit before sending even a disabled plan to the exit.
func Dispatch(ctx context.Context, tx pgx.Tx, p Publication) error {
	saved, err := p.saved()
	if tx == nil || err != nil || !hasPreparationTime(p.Proof) {
		return ErrChanged
	}
	v, err := sqlcgen.New(tx).DispatchAWGPort(ctx, sqlcgen.DispatchAWGPortParams{
		ID: p.Request.ID, Device: p.Request.DeviceID, Node: p.Proof.ExitNodeID, Saved: saved,
		Installation: p.Installation, Generation: p.Generation, RouteDigest: p.RouteDigest,
	})
	if err != nil {
		return fmt.Errorf("dispatch AWG port: %w", err)
	}
	if v != 2 || !hasPreparationTime(p.Proof) {
		return ErrChanged
	}
	return nil
}

// PinIntent records the digest of the verified exit journal before any
// activation. It is create-only. An uncertain commit never grants a retry.
func PinIntent(ctx context.Context, tx pgx.Tx, p Publication, intent [32]byte) error {
	return pinIntent(ctx, tx, p, intent, false)
}

// RecoverWithdrawalIntent accepts the verified agent journal only after
// withdrawal raced with dispatch. It cannot authorize activation or renewal.
func RecoverWithdrawalIntent(ctx context.Context, tx pgx.Tx, p Publication, intent [32]byte) error {
	return pinIntent(ctx, tx, p, intent, true)
}

func pinIntent(ctx context.Context, tx pgx.Tx, p Publication, intent [32]byte, recovery bool) error {
	saved, err := p.saved()
	if tx == nil || err != nil || intent == [32]byte{} || (!recovery && !hasPreparationTime(p.Proof)) {
		return ErrChanged
	}
	id, err := sqlcgen.New(tx).PinAWGPortIntent(ctx, sqlcgen.PinAWGPortIntentParams{
		ID: p.Request.ID, Device: p.Request.DeviceID, Node: p.Proof.ExitNodeID, Saved: saved,
		Installation: p.Installation, Generation: p.Generation, RouteDigest: p.RouteDigest, IntentHash: intent[:], Recovery: recovery,
	})
	if err != nil {
		return fmt.Errorf("pin AWG port intent: %w", err)
	}
	if id != p.Installation || (!recovery && !hasPreparationTime(p.Proof)) {
		return ErrChanged
	}
	return nil
}

// ConfirmCleanup does not require a live grant. Losing access must not
// strand an authenticated withdrawal. Matching replays are read-only.
func ConfirmCleanup(ctx context.Context, tx pgx.Tx, p Publication, ack CleanupReceipt) (Status, error) {
	saved, err := p.saved()
	if tx == nil || err != nil || ack.Reservation != p.Request.ID || ack.Exit != p.Proof.ExitNodeID || ack.Generation != p.Generation ||
		ack.Installation != p.Installation || ack.Attempt == uuid.Nil || ack.Intent == [32]byte{} || (ack.Withdrawal != 3 && ack.Withdrawal != 4) {
		return Status{}, ErrChanged
	}
	// Same record layout as the exit's persisted cleanup ticket. The
	// authenticated transport, not this checksum, establishes provenance.
	if ack.RecordSHA256 != sha256.Sum256(append(ack.Intent[:], ack.Attempt[:]...)) {
		return Status{}, ErrChanged
	}
	q := sqlcgen.New(tx)
	arg := sqlcgen.FinishAWGPortCleanupParams{
		ID: p.Request.ID, Device: p.Request.DeviceID, Node: ack.Exit, Saved: saved,
		Installation: ack.Installation, Generation: ack.Generation, RouteDigest: p.RouteDigest,
		IntentHash: ack.Intent[:], Withdrawal: ack.Withdrawal, Cleanup: ack.Attempt, RecordHash: ack.RecordSHA256[:],
	}
	v, err := q.FinishAWGPortCleanup(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		v, err = q.ReadAWGPortCleanup(ctx, sqlcgen.ReadAWGPortCleanupParams{
			ID: arg.ID, Device: arg.Device, Node: arg.Node, Saved: saved, Installation: arg.Installation, Generation: arg.Generation,
			RouteDigest: arg.RouteDigest, IntentHash: arg.IntentHash, Withdrawal: arg.Withdrawal, Cleanup: arg.Cleanup,
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Status{}, ErrChanged
	}
	if err != nil {
		return Status{}, fmt.Errorf("confirm AWG port cleanup: %w", err)
	}
	return Status{Status: "released", Version: v}, nil
}

// LockRouterGrants returns the complete active set. The caller rechecks
// authority for every entry. Fail the entire read on inconsistent evidence.
func LockRouterGrants(ctx context.Context, tx pgx.Tx, device uuid.UUID) ([]RouterGrant, error) {
	if tx == nil || device == uuid.Nil {
		return nil, ErrChanged
	}
	rows, err := sqlcgen.New(tx).ListAWGRouterPorts(ctx, device)
	if err != nil {
		return nil, fmt.Errorf("read AWG router grants: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrChanged
	}
	grants := make([]RouterGrant, len(rows))
	for i, row := range rows {
		if !row.Confirmed || len(row.ActivationSha256) != 32 || [32]byte(row.ActivationSha256) == [32]byte{} {
			return nil, ErrChanged
		}
		a, err := decodeApplication(row.Proof, row.ID, device, row.Installation, row.Generation, row.RouteDigest, row.Intent, row.LeafSha256)
		if err != nil {
			return nil, err
		}
		grants[i] = RouterGrant{a, [32]byte(row.ActivationSha256)}
	}
	return grants, nil
}

// ReadWithdrawal restores only the exact dispatched withdrawal or its durable receipt.
// A missing anchor is recoverable only for a dispatch overtaken by revoke.
func ReadWithdrawal(ctx context.Context, tx pgx.Tx, device, id uuid.UUID, version int64) (Withdrawal, error) {
	var none [32]byte
	if tx == nil || device == uuid.Nil || id == uuid.Nil || version != 3 && version != 4 {
		return Withdrawal{}, ErrChanged
	}
	row, err := sqlcgen.New(tx).ReadAWGPortWithdrawal(ctx, sqlcgen.ReadAWGPortWithdrawalParams{Device: device, ID: id, Withdrawal: version})
	if err != nil {
		return Withdrawal{}, fmt.Errorf("read port withdrawal: %w", err)
	}
	var saved struct {
		Request Request
		Proof   Proof
	}
	if json.Unmarshal(row.Proof, &saved) != nil || saved.Request.ID != id || saved.Request.DeviceID != device {
		return Withdrawal{}, ErrChanged
	}
	p := Publication{Request: saved.Request, Proof: saved.Proof, Installation: row.Installation, Generation: row.Generation, RouteDigest: row.RouteDigest}
	if _, err = p.saved(); err != nil {
		return Withdrawal{}, err
	}
	if len(row.LeafSha256) != 32 || [32]byte(row.LeafSha256) == none {
		return Withdrawal{}, ErrChanged
	}
	result := Withdrawal{Publication: p, Leaf: [32]byte(row.LeafSha256), Completed: row.Completed}
	if len(row.IntentHash) == 0 && version == 3 && !row.Completed {
		return result, nil
	}
	if len(row.IntentHash) != 32 || [32]byte(row.IntentHash) == none {
		return Withdrawal{}, ErrChanged
	}
	result.Intent = [32]byte(row.IntentHash)
	return result, nil
}

// LockWithdrawal serializes concurrent readbacks only after the exchange.
// Read Committed needs a separate statement to observe the winner's anchor.
func LockWithdrawal(ctx context.Context, tx pgx.Tx, old Withdrawal, version int64) (Withdrawal, error) {
	p := old.Publication
	if tx == nil {
		return Withdrawal{}, ErrChanged
	}
	if _, err := sqlcgen.New(tx).LockAWGPortWithdrawal(ctx, sqlcgen.LockAWGPortWithdrawalParams{ID: p.Request.ID, Installation: p.Installation}); err != nil {
		return Withdrawal{}, fmt.Errorf("lock AWG port withdrawal: %w", err)
	}
	next, err := ReadWithdrawal(ctx, tx, p.Request.DeviceID, p.Request.ID, version)
	if err != nil {
		return Withdrawal{}, err
	}
	if next.Publication != p || old.Leaf != next.Leaf || (old.Intent != [32]byte{} && next.Intent != old.Intent) {
		return Withdrawal{}, ErrChanged
	}
	return next, nil
}
