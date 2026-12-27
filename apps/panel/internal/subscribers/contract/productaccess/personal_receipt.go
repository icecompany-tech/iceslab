package productaccess

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/personal_source"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/sqlcgen"
)

// PersonalReceipt is the last fenced command for a user's personal source on
// a node. ExpiresAt is the command's absolute deadline in Unix milliseconds.
type PersonalReceipt struct {
	AssignmentID, BindingID, UserID, NodeID, LeaseID, XrayUUID, AddressID uuid.UUID
	AssignmentVersion, BindingVersion, LeaseVersion, Revision, ExpiresAt  int64
	Pending                                                               bool
}

// ListPersonalReceipts includes pending and stale rows so the worker can revoke
// them. A confirmed row is an ACK, not a current authorization decision.
func ListPersonalReceipts(ctx context.Context, db DBTX) ([]PersonalReceipt, error) {
	rows, err := sqlcgen.New(db).ListPersonalReceipts(ctx)
	if err != nil {
		return nil, errors.New("list personal source receipts failed")
	}
	out := make([]PersonalReceipt, 0, len(rows))
	for _, row := range rows {
		out = append(out, PersonalReceipt{
			AssignmentID: row.AssignmentID, BindingID: row.BindingID, UserID: row.UserID, NodeID: row.NodeID,
			LeaseID: row.LeaseID, XrayUUID: row.XrayUuid, AddressID: row.AddressID,
			AssignmentVersion: row.AssignmentVersion, BindingVersion: row.BindingVersion, LeaseVersion: row.LeaseVersion,
			Revision: row.Revision, ExpiresAt: row.ExpiresAt, Pending: row.Pending,
		})
	}
	return out, nil
}

// PutPersonalReceipt reserves a new revision before sending a command. At the
// same revision only an exactly matching pending command may be confirmed.
func PutPersonalReceipt(ctx context.Context, tx personalsource.Tx, receipt PersonalReceipt) error {
	if tx == nil || !receipt.valid() {
		return ErrInvalid
	}
	written, err := sqlcgen.New(tx).PutPersonalReceipt(ctx, sqlcgen.PutPersonalReceiptParams{
		AssignmentID: receipt.AssignmentID, BindingID: receipt.BindingID, UserID: receipt.UserID, NodeID: receipt.NodeID,
		LeaseID: receipt.LeaseID, XrayUuid: receipt.XrayUUID, AddressID: receipt.AddressID,
		AssignmentVersion: receipt.AssignmentVersion, BindingVersion: receipt.BindingVersion, LeaseVersion: receipt.LeaseVersion,
		Revision: receipt.Revision, ExpiresAt: receipt.ExpiresAt, Pending: receipt.Pending, SharedTicket: IsSharedTicket(receipt.LeaseID),
	})
	if err != nil {
		return errors.New("store personal source receipt failed")
	}
	if written != 1 {
		return fmt.Errorf("store personal source receipt: %w", ErrConflict)
	}
	return nil
}

// PersonalReceiptRecovering distinguishes an invalidated, still-live roster
// fence from an in-flight command. Neither can authorize a subscription.
func PersonalReceiptRecovering(ctx context.Context, tx personalsource.Tx, r PersonalReceipt) (bool, error) {
	if tx == nil || !r.valid() || !r.Pending {
		return false, ErrInvalid
	}
	ok, err := sqlcgen.New(tx).PersonalReceiptRecovering(ctx, sqlcgen.PersonalReceiptRecoveringParams{
		UserID: r.UserID, NodeID: r.NodeID, Revision: r.Revision,
	})
	if err != nil {
		return false, errors.New("read personal recovery fence failed")
	}
	return ok, nil
}

// InvalidatePersonalReceipt hides the previous roster ACK until a fresh delivery.
func InvalidatePersonalReceipt(ctx context.Context, tx personalsource.Tx, userID, nodeID uuid.UUID, throughRevision int64) error {
	return invalidatePersonalReceipt(ctx, tx, userID, nodeID, throughRevision, false)
}

// FencePersonalWithdrawal also cuts off the former deadline. If the removal
// times out, the resulting fence must never be treated as a live recovery.
func FencePersonalWithdrawal(ctx context.Context, tx personalsource.Tx, userID, nodeID uuid.UUID, throughRevision int64) error {
	return invalidatePersonalReceipt(ctx, tx, userID, nodeID, throughRevision, true)
}

func invalidatePersonalReceipt(ctx context.Context, tx personalsource.Tx, userID, nodeID uuid.UUID, throughRevision int64, withdrawal bool) error {
	if tx == nil || userID == uuid.Nil || nodeID == uuid.Nil || throughRevision <= 0 {
		return ErrInvalid
	}
	if err := sqlcgen.New(tx).InvalidatePersonalReceipt(ctx, sqlcgen.InvalidatePersonalReceiptParams{
		UserID: userID, NodeID: nodeID, ThroughRevision: throughRevision, Withdrawal: withdrawal,
	}); err != nil {
		return errors.New("invalidate personal source receipt failed")
	}
	return nil
}

// DropPersonalReceipt forgets command details after a removal ACK, while
// retaining the revision fence. An older removal cannot erase a newer command.
func DropPersonalReceipt(ctx context.Context, tx personalsource.Tx, userID, nodeID uuid.UUID, throughRevision int64) error {
	if tx == nil || userID == uuid.Nil || nodeID == uuid.Nil || throughRevision <= 0 {
		return ErrInvalid
	}
	if err := sqlcgen.New(tx).DropPersonalReceipt(ctx, sqlcgen.DropPersonalReceiptParams{
		UserID: userID, NodeID: nodeID, ThroughRevision: throughRevision,
	}); err != nil {
		return errors.New("drop personal source receipt failed")
	}
	return nil
}

func (r PersonalReceipt) valid() bool {
	return r.AssignmentID != uuid.Nil && r.BindingID != uuid.Nil && r.UserID != uuid.Nil &&
		r.NodeID != uuid.Nil && r.LeaseID != uuid.Nil && r.XrayUUID != uuid.Nil && r.AddressID != uuid.Nil &&
		r.AssignmentVersion > 0 && r.BindingVersion > 0 && r.LeaseVersion > 0 && r.Revision > 0 &&
		r.ExpiresAt > 0 && r.ExpiresAt <= time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC).UnixMilli()
}

// Private leases are random UUIDv4s. A server-issued UUIDv5 names an exact
// shared reservation and is never accepted via the private attach API.
// Both kinds stay leased for older policy readers, which deny ordinary access.
func IsSharedTicket(id uuid.UUID) bool {
	return id.Version() == 5 && id.Variant() == uuid.RFC4122
}
