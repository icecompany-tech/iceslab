package contract

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/sqlcgen"
)

// ResetScheduledUsage acts on an existing usage row, like the scheduled
// Fastify updateMany. An absent row emits a zero-usage reset without creating
// billing state. The caller holds FOR UPDATE on the user's parent row in tx.
func ResetScheduledUsage(ctx context.Context, tx sqlcgen.DBTX, id uuid.UUID, at time.Time, rollingCutoff *time.Time) (int64, bool, error) {
	q := sqlcgen.New(tx)
	used, err := q.LockTrafficUsedBytes(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("lock scheduled traffic: %w", err)
	}
	if rollingCutoff != nil {
		rows, err := q.TrafficOf(ctx, []uuid.UUID{id})
		if err != nil {
			return 0, false, fmt.Errorf("read rolling traffic timestamp: %w", err)
		}
		if len(rows) != 1 {
			return 0, false, errors.New("locked traffic row disappeared")
		}
		if last := rows[0].LastTrafficResetAt; last != nil && !last.Before(*rollingCutoff) {
			return 0, false, nil
		}
	}
	if err = q.ClearTrafficUsage(ctx, sqlcgen.ClearTrafficUsageParams{UserID: id, ResetAt: at}); err != nil {
		return 0, false, fmt.Errorf("clear scheduled traffic: %w", err)
	}
	return used, true, nil
}
