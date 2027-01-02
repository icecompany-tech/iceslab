package parity_test

import (
	"context"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestScheduledRetentionMetering(t *testing.T) {
	checkRetention(t, []retentionCase{
		{"node_minute_traffic", "minute", 1, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return metering.PruneMinuteTraffic(ctx, tx, now)
		}, false, false},
		{"node_user_usage_history", "date", 180, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return metering.PruneNodeUserUsage(ctx, tx, now)
		}, false, true},
		{"node_usage_history", "hour", 800, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return metering.PruneNodeUsage(ctx, tx, now)
		}, false, false},
	})
}
