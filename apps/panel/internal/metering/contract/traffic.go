package contract

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Traffic is a user's traffic row: consumed bytes, presence and the last node.
type Traffic struct {
	UsedBytes, LifetimeBytes int64
	LastResetAt              *time.Time
	OnlineAt                 *time.Time
	FirstConnectedAt         *time.Time
	LastNodeID               *uuid.UUID
}

// TrafficRows answers about the users' traffic rows.
type TrafficRows struct{ store *store }

// Of gives the row of each asked user that has one.
func (t *TrafficRows) Of(ctx context.Context, users []uuid.UUID) (map[uuid.UUID]Traffic, error) {
	return t.store.trafficOf(ctx, users)
}
