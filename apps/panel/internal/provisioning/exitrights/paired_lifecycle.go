package exitrights

import (
	"math"
	"time"

	"github.com/google/uuid"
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

func (c PairChange) transition(l Lease, now time.Time) (Lease, error) {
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
