package awgdevices

import (
	"context"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// CheckPortOwner runs under the grant, device and delivery locks. It never
// changes the roster. Consume a fresh approval once, before contacting the
// exit, then repeat all association checks before returning any parameters.
func (o OwnerIssue) CheckPortOwner(ctx context.Context, tx pgx.Tx, ref PeerRef, consume bool) error {
	if tx == nil || !o.valid() || !o.validAssertion() || o.Identity != ref.Identity || o.ExpectedRevision <= 0 || o.ExpectedRevision != ref.DeviceRevision {
		return ErrInvalid
	}
	if err := o.lockOwner(ctx, tx); err != nil {
		return err
	}
	q := sqlcgen.New(tx)
	d, err := q.ReadAWGDevice(ctx, o.DeviceID)
	if err != nil || d.Revoked || d.OwnerID != o.OwnerID || d.OwnerVersion != o.OwnerVersion || d.ProfileID != o.ProfileID || d.Revision != o.ExpectedRevision || d.PublicKey != o.PublicKey || d.PskSha256 != o.PSKSHA256 {
		return ErrConflict
	}
	var state deliveryState
	if err = state.loadBinding(ctx, tx, ref.Target, ref.Identity); err != nil {
		return err
	}
	if (state.geometry != nil) != o.Generation3 || !o.fresh() {
		return ErrConflict
	}
	if consume {
		return claimOwnerOperation(ctx, q, o.OperationID)
	}
	return nil
}
