package app

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func dedicatedExpiryPool(t *testing.T, ctx context.Context, logger *slog.Logger) *pgxpool.Pool {
	t.Helper()
	const database = "iceslab_dedicated_expiry_test"
	dsn := os.Getenv("ICESLAB_DEDICATED_EXPIRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 dedicated expiry database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/"+database || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		t.Fatal("unsafe dedicated expiry DSN")
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("unsafe dedicated expiry port")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Port != uint16(port) || cfg.ConnConfig.Database != database {
		t.Fatal("unexpected expiry database configuration")
	}
	for _, alt := range cfg.ConnConfig.Fallbacks {
		if alt.Host != "127.0.0.1" || alt.Port != uint16(port) {
			t.Fatal("nonlocal expiry database fallback")
		}
	}
	cfg.MaxConns = 12
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open expiry database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
 AND inet_server_port()=$2 AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
 AND to_regnamespace('panel') IS NULL AND to_regnamespace('panel_scheduler') IS NULL
 AND NOT EXISTS(SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database, int(port)).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("expected a fresh local expiry database")
	}
	if err = schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap expiry database")
	}
	return pool
}

// Exercise the production registration. No direct Work call, manual
// enqueue, agent endpoints, synthetic ACK or substitute clock.
func TestDedicatedExpirySchedulerPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	logger := slog.New(slog.DiscardHandler)
	pool := dedicatedExpiryPool(t, ctx, logger)
	checkDedicatedExpiryCases(t, ctx, pool)
	checkDedicatedExpiryBatch(t, ctx, pool)
	const queue = "dedicated_lease_expire"
	_, err := pool.Exec(ctx, `INSERT INTO panel.exit_leases(
 id,operation_key,version,state,user_id,pool_id,product,protocol,candidate_id,node_id,public_ip,
 expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,
 candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
 SELECT gen_random_uuid(),'due-'||i,7,CASE WHEN i=3 THEN 'active' ELSE 'reserved' END,'user-'||i,'pool','product','xray','addr-'||i,'node-'||i,
 '192.0.2.10'::inet+i,clock_timestamp()+CASE WHEN i=3 THEN interval '2 seconds' ELSE interval '-1 minute' END,1000000000,1000000000,'test','dedicated_node','user-'||i,
 1,1,true,true,'confirmed' FROM generate_series(1,3) AS i`)
	if err != nil {
		t.Fatal("expiry reservation fixture failed")
	}
	// One transaction holds two rows. It extends the active lease before
	// expiry and keeps that write uncommitted across the original deadline.
	blocked, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin expiry contention")
	}
	defer func() { _ = blocked.Rollback(ctx) }()
	if tag, e := blocked.Exec(ctx, `SELECT 1 FROM panel.exit_leases WHERE operation_key IN ('due-2','due-3') FOR UPDATE`); e != nil || tag.RowsAffected() != 2 {
		t.Fatal("lock expiry candidates")
	}
	if tag, e := blocked.Exec(ctx, `UPDATE panel.exit_leases SET version=version+1, expires_at=clock_timestamp()+interval '1 hour'
 WHERE operation_key='due-3' AND state='active' AND version=7 AND expires_at>clock_timestamp()`); e != nil || tag.RowsAffected() != 1 {
		t.Fatal("expiry fixture failed to extend the active lease in time")
	}
	// A separate session sees the old deadline, not the uncommitted write.
	if _, err := pool.Exec(ctx, `SELECT pg_sleep(greatest(0,extract(epoch FROM (expires_at-clock_timestamp()))::float8))
 FROM panel.exit_leases WHERE operation_key='due-3'`); err != nil {
		t.Fatal("wait for the original expiry deadline")
	}
	client, err := scheduleClient(pool, logger, &standScheduleRuntime{pool: pool, logger: logger})
	if err != nil || client.Start(ctx) != nil {
		t.Fatal("start expiry scheduler")
	}
	defer func() {
		drain, done := context.WithTimeout(context.Background(), 8*time.Second)
		defer done()
		if client.StopAndCancel(drain) != nil {
			t.Error("stop expiry scheduler")
		}
	}()
	awaitPass := func(after int64) int64 {
		t.Helper()
		timeout := time.NewTimer(14 * time.Second)
		defer timeout.Stop()
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		for {
			var id int64
			var failures int
			err = pool.QueryRow(ctx, `SELECT coalesce(max(id) FILTER (WHERE state='completed'),0),
       count(*) FILTER(WHERE state IN ('discarded','cancelled','retryable') OR attempt>1)
       FROM panel_scheduler.river_job WHERE kind=$1 AND queue=$1`, queue).Scan(&id, &failures)
			if err != nil || failures != 0 {
				t.Fatal("expiry scheduler failure")
			}
			if id > after {
				return id
			}
			select {
			case <-ctx.Done():
				t.Fatal("expiry scheduler cancelled")
			case <-timeout.C:
				t.Fatal("expiry scheduler never completed a pass")
			case <-ticker.C:
			}
		}
	}
	verify := func(want string) {
		t.Helper()
		var got string
		err = pool.QueryRow(ctx, `SELECT string_agg(state||'/'||version,',' ORDER BY operation_key)
 FROM panel.exit_leases WHERE operation_key IN ('due-1','due-2','due-3')`).Scan(&got)
		if err != nil || got != want {
			t.Fatal("expiry scheduler changed unexpected leases")
		}
	}
	first := awaitPass(0)
	verify("withdrawing/8,reserved/7,active/7")
	if blocked.Commit(ctx) != nil {
		t.Fatal("expiry concurrent update failed")
	}
	awaitPass(first)
	verify("withdrawing/8,withdrawing/8,active/8")
}
