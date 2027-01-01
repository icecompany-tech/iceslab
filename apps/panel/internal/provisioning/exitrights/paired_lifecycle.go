package exitrights

import (
	"context"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The service owns the assignment and authenticates the operator. Discover
// the partner from the locked Xray reservation, never from a request ID.
type PairChange struct {
	UserID, ProductID, LeaseID uuid.UUID
	LeaseVersion, AWGVersion   int64
	Action                     string
	Extension                  time.Duration
}

type PairResult struct {
	LeaseVersion           int64
	AWGLeaseID, ExitNodeID uuid.UUID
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
	transition := func(l Lease) (Lease, error) {
		if !now.Before(l.ExpiresAt) {
			return Lease{}, ErrExpired
		}
		m := managerForLease(l)
		action := LeaseAction{LeaseID: l.ID, Version: l.Version, OperationKey: l.OperationKey}
		switch {
		case c.Action == "pausePair" && c.Extension == 0:
			return m.Pause(action)
		case c.Action == "renewPausedPair" && l.State == LeasePaused && c.Extension > 0 && c.Extension%time.Second == 0:
			remaining := l.ExpiresAt.Sub(now)
			if remaining > time.Duration(math.MaxInt64)-c.Extension {
				return Lease{}, ErrLeaseState
			}
			return m.Renew(action, remaining+c.Extension, now)
		case c.Action == "resumePair" && c.Extension == 0:
			return m.Resume(action, now)
		default:
			return Lease{}, ErrLeaseState
		}
	}
	nextX, err := transition(x)
	if err != nil {
		return PairResult{}, err
	}
	nextA, err := transition(a)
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
