package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/binary"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// The keys are coordination locks, not credentials. Take both or fail
// the transaction. The issuer and lookup service share the primary DB.
func (p Publication) armKeys(intent [32]byte) (sqlcgen.HasAWGPortArmParams, error) {
	if p.Installation == uuid.Nil || p.Request.ID == uuid.Nil || intent == ([32]byte{}) {
		return sqlcgen.HasAWGPortArmParams{}, ErrChanged
	}
	h := sha256.New()
	h.Write([]byte("iceslab.awg-port.arm.v1"))
	h.Write(p.Request.ID[:])
	h.Write(p.Installation[:])
	h.Write(intent[:])
	sum := h.Sum(nil)
	keys := sqlcgen.HasAWGPortArmParams{FirstKey: int64(binary.BigEndian.Uint64(sum)), SecondKey: int64(binary.BigEndian.Uint64(sum[8:]))}
	if keys.FirstKey == keys.SecondKey {
		return sqlcgen.HasAWGPortArmParams{}, ErrChanged
	}
	return keys, nil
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
