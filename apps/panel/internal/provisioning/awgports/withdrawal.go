package awgports

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

type Withdrawal struct {
	Publication
	Intent, Leaf [32]byte
	Completed    bool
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
		return Withdrawal{}, err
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

// CleanupScope commits to the exit's installed mapping, including the
// application version (2). The route digest covers the full GRE plan.
func (p Publication) CleanupScope() [32]byte {
	r, b := p.Request, p.Proof
	return sha256.Sum256([]byte(fmt.Sprintf("iceslab-port-v1|%s|2|%s|%s|%d|%s|%s|%s|%d|%d|%d|%s|%s|%d|%s|%d",
		r.ID, r.DeviceID, b.LeaseID, b.LeaseVersion, b.LocalIP, b.PeerIP, r.Transport, r.First, r.Last, r.PeerFirst, b.LinkID, r.AttemptID, r.RouteRevision, p.RouteDigest, b.RouteDeadline.Unix())))
}
