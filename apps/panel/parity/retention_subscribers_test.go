package parity_test

import (
	"context"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestScheduledRetentionSubscribers(t *testing.T) {
	checkRetention(t, []retentionCase{
		{"hwid_user_devices", "last_seen_at", 90, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return subscribers.PruneHWIDDevices(ctx, tx, now)
		}, false, false},
	})
}
