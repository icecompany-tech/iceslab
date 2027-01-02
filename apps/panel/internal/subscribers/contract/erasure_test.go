package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPruneDeletedUsersCommitsBoundedBatches(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid synthetic test database")
	}
	cfg.MinConns, cfg.MaxConns = 0, 1
	cfg.MaxConnLifetime = time.Hour
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("synthetic DB unavailable")
	}
	defer pool.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	count := func(table string, want int) {
		t.Helper()
		var n int
		if e := pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); e != nil || n != want {
			t.Fatalf("%s: %d, want %d (%v)", table, n, want, e)
		}
	}
	// Each table is confined to this connection, including the synthetic cascading FK.
	exec(`CREATE TEMP TABLE users AS SELECT id,source_id,deleted_at FROM public.users WITH NO DATA;
 ALTER TABLE users ADD PRIMARY KEY(id);
 CREATE TEMP TABLE erased_user_sources (LIKE public.erased_user_sources INCLUDING ALL);
 CREATE TEMP TABLE node_user_traffic_snapshot AS SELECT user_id FROM public.node_user_traffic_snapshot WITH NO DATA;
 CREATE TEMP TABLE synthetic_child(user_id uuid REFERENCES users(id) ON DELETE CASCADE);
 CREATE TEMP TABLE erased_batch_trace(xid bigint);
 CREATE FUNCTION pg_temp.log_erased_batch() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN INSERT INTO erased_batch_trace VALUES(txid_current()); RETURN OLD; END$$;
 CREATE TRIGGER traced AFTER DELETE ON users FOR EACH ROW EXECUTE FUNCTION pg_temp.log_erased_batch();
 CREATE FUNCTION pg_temp.reject_erasure() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic refusal'; END$$;
 CREATE TRIGGER reject_erasure BEFORE DELETE ON users FOR EACH STATEMENT EXECUTE FUNCTION pg_temp.reject_erasure()`)
	now := time.Date(2026, 12, 10, 14, 12, 0, 987123456, time.UTC)
	cutoff := now.Truncate(time.Millisecond).Add(-30 * 24 * time.Hour)
	exec(`INSERT INTO users SELECT gen_random_uuid(),CASE WHEN n<501 THEN 'source-'||n ELSE NULL END,$1::timestamptz FROM generate_series(1,501) n`, cutoff.Add(-time.Microsecond))
	exec(`INSERT INTO users VALUES(gen_random_uuid(),'equal',$1),(gen_random_uuid(),'new',$2),(gen_random_uuid(),'live',NULL)`, cutoff, cutoff.Add(time.Microsecond))
	exec(`INSERT INTO synthetic_child SELECT id FROM users; INSERT INTO node_user_traffic_snapshot SELECT id FROM users`)
	hash := func(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
	original := cutoff.Add(-time.Hour)
	exec("INSERT INTO erased_user_sources VALUES($1,$2)", hash("source-1"), original)
	if got, e := PruneDeletedUsers(ctx, pool, now); e == nil || got != 0 {
		t.Fatalf("forced rollback count %d, error %v", got, e)
	}
	count("users", 504)
	count("synthetic_child", 504)
	count("node_user_traffic_snapshot", 504)
	count("erased_user_sources", 1)
	count("erased_batch_trace", 0)
	exec("DROP TRIGGER reject_erasure ON users")
	got, e := PruneDeletedUsers(ctx, pool, now)
	if e != nil || got != 501 {
		t.Fatalf("erasure count %d, error %v", got, e)
	}
	count("synthetic_child", 3)
	count("node_user_traffic_snapshot", 3)
	count("users", 3)
	count("erased_user_sources", 500)
	var remaining []string
	if e = pool.QueryRow(ctx, "SELECT array_agg(source_id ORDER BY source_id) FROM users").Scan(&remaining); e != nil || len(remaining) != 3 || remaining[0] != "equal" || remaining[1] != "live" || remaining[2] != "new" {
		t.Fatalf("surviving rows %v", remaining)
	}
	var batches []int64
	if e = pool.QueryRow(ctx, "SELECT array_agg(n ORDER BY n) FROM (SELECT count(*) n FROM erased_batch_trace GROUP BY xid) a").Scan(&batches); e != nil || len(batches) != 2 || batches[0] != 1 || batches[1] != 500 {
		t.Fatalf("committed batches %v", batches)
	}
	var stamp time.Time
	if e = pool.QueryRow(ctx, "SELECT erased_at FROM erased_user_sources WHERE source_id_sha256=$1", hash("source-1")).Scan(&stamp); e != nil || !stamp.Equal(original) {
		t.Fatal("replaced existing tombstone", e)
	}
	var ok bool
	if e = pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM erased_user_sources WHERE source_id_sha256=$1)", hash("source-2")).Scan(&ok); e != nil || !ok {
		t.Fatal("missing source hash", e)
	}
	got, e = PruneDeletedUsers(ctx, pool, now)
	if e != nil || got != 0 {
		t.Fatalf("idempotency %d: %v", got, e)
	}
}
