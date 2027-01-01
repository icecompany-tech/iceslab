package parity_test

import (
	"testing"
	"time"
)

// The relay closes keep-alives and rejects new connections. Only the
// management transport is partitioned. Keep the original clients running.
func checkNoAdsOutage(t *testing.T, f productAccessOperator, relay *e4PersonalRelay, refused int, prior int64, child string, args []any, wait func(string, string, ...any), phase func(string), ledger func() string, observed string) (int64, time.Time, int64) {
	t.Helper()
	var id int64
	var due time.Time
	for i, name := range []string{"offline", "offline-again"} {
		const rev = "(metadata#>>'{output,revision}')::bigint"
		const pending = " AND state='scheduled' AND metadata#>>'{output,state}'='agent-unconfirmed' AND metadata#>>'{output,action}' IS NULL AND metadata#>>'{output,drawingDigest}' IS NULL"
		wait(name, "SELECT EXISTS(SELECT 1"+child+pending+" AND "+rev+">$4 AND (metadata->>'snoozes')::int=$5)", args[0], args[1], args[2], prior, i+1)
		var job, revision int64
		var next time.Time
		err := f.pool.QueryRow(f.ctx, "SELECT id,scheduled_at,"+rev+child+pending+" AND scheduled_at BETWEEN attempted_at + interval '14 seconds' AND clock_timestamp()+interval '16 seconds'", args...).Scan(&job, &next, &revision)
		n := relay.setOffline(true)
		if err != nil || job <= 0 || id != 0 && job != id || !next.After(due) || revision <= prior || n <= refused || ledger() != observed {
			t.Fatalf("missing unconfirmed withdrawal %d", i+1)
		}
		id, due, prior, refused = job, next, revision, n
		phase(name)
		var stillPending bool
		if f.pool.QueryRow(f.ctx, "SELECT scheduled_at=$2 AND clock_timestamp()<scheduled_at"+" FROM panel.river_job WHERE id=$1"+pending, id, due).Scan(&stillPending) != nil || !stillPending || ledger() != observed {
			t.Fatal("outage crossed retry boundary")
		}
	}
	relay.setOffline(false)
	return id, due, prior
}
