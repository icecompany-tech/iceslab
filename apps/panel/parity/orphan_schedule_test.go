package parity_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type orphanQueue struct {
	queue *membership.Queue
	fail  bool
}

func (q orphanQueue) EnqueueUserUpdate(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
	if !e.ReconcileMembership || len(e.Changes) > 0 || e.StatusChange != nil || e.TrafficResetPreviousBytes != nil || e.Lifecycle != "" {
		return errors.New("orphan unexpectedly changes a user")
	}
	if err := q.queue.EnqueueMembership(ctx, tx, e.UserID); err != nil {
		return err
	}
	if q.fail {
		return errors.New("synthetic error after River insert")
	}
	return nil
}

func TestScheduledOrphanMembership(t *testing.T) {
	dsn := os.Getenv("ICESLAB_ORPHAN_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated iceslab_orphan_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_orphan_test" || u.RawQuery != "" {
		t.Fatal("expected dedicated iceslab_orphan_test database on IPv4 loopback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	scalar := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if scalar("SELECT count(*) FROM users") != 0 || scalar("SELECT count(*) FROM nodes") != 0 {
		t.Fatal("requires empty synthetic database")
	}
	var inserted []string
	defer func() {
		_, err := pool.Exec(ctx, "DELETE FROM users WHERE id::text=ANY($1::text[])", inserted)
		if err != nil {
			t.Error(err)
		}
	}()
	now := time.Date(2028, 1, 5, 23, 50, 0, 0, time.UTC)
	add := func(status string, at time.Time, deleted bool) uuid.UUID {
		t.Helper()
		id := uuid.New()
		str := id.String()
		exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,created_at,updated_at,deleted_at)
  VALUES($1,$2,$3,$4,$5,'fixture','fixture','fixture','fixture',$1,$6,$7,CASE WHEN $8::bool THEN $7::timestamptz ELSE NULL END)`,
			id, str[:8], "orphan-"+str, status, str, now.Add(-72*time.Hour), at, deleted)
		inserted = append(inserted, str)
		return id
	}
	eligible := []uuid.UUID{add("disabled", now.Add(-15*time.Minute), false), add("limited", now.Add(-24*time.Hour), false), add("expired", now.Add(-time.Hour), false), add("active", now.Add(-time.Hour), true)}
	recent := add("limited", now.Add(-15*time.Minute+time.Microsecond), false)
	stale := add("disabled", now.Add(-24*time.Hour-time.Microsecond), false)
	active := add("active", now.Add(-time.Hour), false)
	for range 129 {
		eligible = append(eligible, add("disabled", now.Add(-3*time.Hour), false))
	}
	q, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	run := func(now time.Time, fail bool) (int, error) {
		w := users.NewUserWriter(pool, orphanQueue{q, fail}, kernel.FixedClock(now))
		return w.ReconcileOrphanUsers(ctx, now.Add(-48*time.Hour))
	}
	countJobs := func() int {
		return scalar(`SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=ANY($1::text[])`, inserted)
	}
	if n, err := run(now, true); err == nil || n != 0 || countJobs() != 0 {
		t.Fatal("failed attempt committed a job or receipt", n, err)
	}
	type result struct {
		n   int
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); n, err := run(now, false); results <- result{n, err} }()
	}
	wg.Wait()
	close(results)
	total := 0
	for r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		total += r.n
	}
	if total != len(eligible) || countJobs() != len(eligible) {
		t.Fatalf("concurrent sweeps enqueued %d / %d jobs, want %d", total, countJobs(), len(eligible))
	}
	if n := scalar(`SELECT count(DISTINCT args->>'userId') FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=ANY($1::text[])`, inserted); n != len(eligible) {
		t.Fatal("duplicate jobs or missing users", n)
	}
	if n := scalar(`SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=ANY($1::text[])`, []string{recent.String(), stale.String(), active.String()}); n != 0 {
		t.Fatal("active/stale/recent subscriber scheduled")
	}
	// A real membership worker consumes the jobs (there are deliberately no nodes).
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(workerCtx, pool, logger) }()
	wait := func(ok func() bool) {
		t.Helper()
		for !ok() {
			select {
			case <-ctx.Done():
				t.Fatal("orphan fixture timed out")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		return scalar(`SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed' AND args->>'userId'=ANY($1::text[])`, inserted) == len(eligible)
	})
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed' AND args->>'userId'=ANY($1::text[])`, inserted)
	if n, err := run(now, false); err != nil || n != 0 || countJobs() != 0 {
		t.Fatal("pruned River history defeated day marker", n, err)
	}
	// A restored user changes under the same row lock as the eligibility reread.
	raced := add("disabled", now.Add(-time.Hour), false)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var holder int
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM users WHERE id=$1 FOR UPDATE", raced).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	rr := make(chan result, 1)
	go func() { n, err := run(now, false); rr <- result{n, err} }()
	wait(func() bool {
		return scalar("SELECT count(*) FROM pg_stat_activity WHERE $1::int=ANY(pg_blocking_pids(pid))", holder) > 0
	})
	if _, err := tx.Exec(ctx, "UPDATE users SET status='active' WHERE id=$1", raced); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if out := <-rr; out.n != 0 || out.err != nil {
		t.Fatal("restored user scheduled", out)
	}
	// At midnight today's bucket opens; the user exactly 24h old aged out and
	// the one previously just too recent aged in.
	if n, err := run(now.Add(10*time.Minute), false); err != nil || n != len(eligible) {
		t.Fatal("UTC rollover", n, err)
	}
	if n := scalar(`SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1`, eligible[1].String()); n != 0 {
		t.Fatal("yesterday's 24-hour boundary requeued")
	}
	if n := scalar(`SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND args->>'userId'=$1`, recent.String()); n != 1 {
		t.Fatal("newly eligible user missing on next day")
	}
	if n, err := run(now.Add(72*time.Hour), false); err != nil || n != 0 {
		t.Fatal("stale users scheduled", n, err)
	}
	if n := scalar("SELECT count(*) FROM panel.orphan_reconcile_receipts WHERE day_bucket IN($1,$2)", now.Unix()/86400, now.Unix()/86400+1); n != 0 {
		t.Fatal("old day hashes retained", n)
	}
}
