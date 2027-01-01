package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// Publication fixes the exact authorization, route and exit process before
// dispatch. The installation is unique to this reservation attempt.
type Publication struct {
	Request                  Request
	Proof                    Proof
	Installation, Generation uuid.UUID
	RouteDigest              string
}

func (p Publication) saved() ([]byte, error) {
	digest, err := hex.DecodeString(p.RouteDigest)
	if err != nil || len(digest) != 32 || [32]byte(digest) == [32]byte{} || hex.EncodeToString(digest) != p.RouteDigest ||
		!p.Request.Valid() || p.Installation == uuid.Nil || p.Generation == uuid.Nil || p.Proof.ExitNodeID == uuid.Nil {
		return nil, ErrChanged
	}
	params, err := reservationParams(p.Request, p.Proof)
	if err != nil {
		return nil, err
	}
	return params.Proof, nil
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

// CleanupReceipt is a trusted transport result after confirmed removal and
// flow drain. Never construct it from operator input or a local timeout.
type CleanupReceipt struct {
	Reservation, Exit, Generation, Installation, Attempt uuid.UUID
	Withdrawal                                           int64
	Intent, RecordSHA256                                 [32]byte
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
