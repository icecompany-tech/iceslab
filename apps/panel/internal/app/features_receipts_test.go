package app

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// assertTrafficReceipts waits for the durable membership delivery receipts used
// by the traffic feature. It reports only counts and state, never job payloads.
func assertTrafficReceipts(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		var adds, removes, live, terminalBad, limited int
		err := pool.QueryRow(ctx, `
			SELECT
				count(*) FILTER (WHERE kind='membership_node' AND state='completed' AND metadata->'output'->>'state'='acknowledged' AND metadata->'output'->>'action'='add'),
				count(*) FILTER (WHERE kind='membership_node' AND state='completed' AND metadata->'output'->>'state'='acknowledged' AND metadata->'output'->>'action'='remove'),
				count(*) FILTER (WHERE kind='membership_node' AND state NOT IN ('completed','discarded','cancelled')),
				count(*) FILTER (WHERE kind='membership_node' AND state IN ('discarded','cancelled'))
			FROM panel.river_job`).Scan(&adds, &removes, &live, &terminalBad)
		if err != nil {
			t.Fatal("read traffic receipts")
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE status='limited'`).Scan(&limited); err != nil {
			t.Fatal("read limited status")
		}
		if adds >= 1 && removes >= 1 && live == 0 && terminalBad == 0 && limited == 1 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("traffic receipts timeout: add=%d remove=%d live=%d terminal=%d limited=%d", adds, removes, live, terminalBad, limited)
		case <-ticker.C:
		}
	}
}
