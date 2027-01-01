package awgports

import (
	"context"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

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
		return zero, e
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
