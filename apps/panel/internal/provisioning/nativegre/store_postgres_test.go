package nativegre

import (
	"errors"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const testDatabaseName = "iceslab_nativegre_test"

func openNativeGREPostgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ICESLAB_NATIVEGRE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a disposable loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+testDatabaseName || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected the dedicated loopback NativeGRE database with sslmode=disable")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid native GRE test database configuration")
	}
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("open native GRE test database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	if err := pool.QueryRow(t.Context(), `SELECT current_database() = $1
		AND inet_server_addr() = '127.0.0.1'::inet AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL AND to_regclass('public.nodes') IS NULL`, testDatabaseName).Scan(&fresh); err != nil || !fresh {
		t.Fatalf("refusing an unexpected or previously initialized native GRE database: %v", err)
	}
	for range 2 {
		if err := schema.Up(t.Context(), dsn); err != nil {
			t.Fatalf("apply private migrations: %v", err)
		}
	}
	return pool
}

func TestNativeGREPostgresStore(t *testing.T) {
	pool := openNativeGREPostgres(t)
	ctx := t.Context()
	store := NewPostgresStore(pool)
	checkDedicatedNodeAdmission(t, pool)
	t.Run("session lock and committed journal during agent call", func(t *testing.T) {
		f := postgresFixture(t, store, 41)
		observed := false
		f.transport.hook = func(call string) error {
			if call != "prepare exit" {
				return nil
			}
			observed = true
			var status string
			var held, inTransaction bool
			err := pool.QueryRow(ctx, `SELECT n.status,
				EXISTS (SELECT FROM pg_locks l WHERE l.locktype='advisory' AND l.granted
					AND l.classid::bigint = (hashtextextended('iceslab.nativegre:' || $1::uuid::text,0) >> 32) & 4294967295
					AND l.objid::bigint = hashtextextended('iceslab.nativegre:' || $1::uuid::text,0) & 4294967295
					AND l.objsubid=1),
				EXISTS (SELECT FROM pg_locks l JOIN pg_stat_activity a ON a.pid=l.pid
					WHERE l.locktype='advisory' AND l.granted
					AND l.classid::bigint = (hashtextextended('iceslab.nativegre:' || $1::uuid::text,0) >> 32) & 4294967295
					AND l.objid::bigint = hashtextextended('iceslab.nativegre:' || $1::uuid::text,0) & 4294967295
					AND l.objsubid=1 AND a.xact_start IS NOT NULL)
				FROM panel.native_gre_journal n WHERE n.link_id=$1`, f.plan.LinkID).Scan(&status, &held, &inTransaction)
			if err != nil || status != string(Applying) || !held || inTransaction {
				t.Fatalf("during external RPC: state=%s lock=%t transaction=%t error=%v", status, held, inTransaction, err)
			}
			other := NewPostgresStore(pool)
			if err := other.WithLink(ctx, f.plan.LinkID, func(Journal) error {
				t.Fatal("a parallel worker entered the locked link")
				return nil
			}); !errors.Is(err, ErrLinkBusy) {
				t.Fatalf("parallel worker: %v", err)
			}
			different := uuid.UUID{15: 99}
			if err := other.WithLink(ctx, different, func(Journal) error { return nil }); err != nil {
				t.Fatalf("unrelated link lock: %v", err)
			}
			return nil
		}
		active, err := f.c.Apply(ctx, f.plan)
		if err != nil || !observed {
			t.Fatalf("apply: %v (observed: %t)", err, observed)
		}
		replay, err := postgresCoordinator(f, NewPostgresStore(pool)).Apply(ctx, f.plan)
		if err != nil || replay != active {
			t.Fatalf("replay read from PostgreSQL: %+v: %v", replay, err)
		}
		assertCalls(t, f, "prepare exit", "prepare entry", "probe exit", "probe entry", "commit exit", "commit entry")
		if err := f.c.Revoke(ctx, f.plan.LinkID, f.plan.Revision); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("restart recovers ambiguous and timed out records", func(t *testing.T) {
		f := postgresFixture(t, store, 42)
		r := postgresRecord(t, f.plan)
		crash := errors.New("worker crash after durable intent")
		if err := store.WithLink(ctx, f.plan.LinkID, func(j Journal) error {
			if err := j.Reserve(ctx, r, f.admission, func() time.Time { return f.now }); err != nil {
				return err
			}
			fence := r.fence(Exit)
			if _, err := f.transport.Prepare(ctx, PrepareRequest{Fence: fence, Plan: f.plan}); err != nil {
				return err
			}
			return crash
		}); !errors.Is(err, crash) {
			t.Fatalf("interrupted worker: %v", err)
		}
		restarted := NewPostgresStore(pool)
		ids, err := restarted.RecoverableLinks(ctx, f.now, 10)
		if err != nil || !reflect.DeepEqual(ids, []uuid.UUID{f.plan.LinkID}) {
			t.Fatalf("recovery scan: %v: %v", ids, err)
		}
		f.c = postgresCoordinator(f, restarted)
		if err := f.c.Recover(ctx, f.plan.LinkID); err != nil || len(f.transport.prepared) != 0 {
			t.Fatalf("recover interrupted prepare: %v", err)
		}
		if _, err := f.c.Apply(ctx, f.plan); !errors.Is(err, ErrWithdrawn) {
			t.Fatalf("withdrawn revision reopened: %v", err)
		}
		f.plan.Revision, f.plan.AttemptID = "2", uuid.UUID{15: 92}
		if _, err := f.c.Apply(ctx, f.plan); err != nil {
			t.Fatalf("successor: %v", err)
		}
		if err := f.c.Recover(ctx, f.plan.LinkID); err != nil || len(f.transport.active) != 2 {
			t.Fatalf("stale recovery task affected current revision: %v", err)
		}
		f.now = f.plan.ValidUntil
		ids, err = restarted.RecoverableLinks(ctx, f.now, 10)
		if err != nil || !reflect.DeepEqual(ids, []uuid.UUID{f.plan.LinkID}) {
			t.Fatalf("expired lease scan: %v: %v", ids, err)
		}
		lost := errors.New("exit cleanup reply lost")
		f.transport.hook = func(call string) error {
			if call == "revoke exit" {
				return lost
			}
			return nil
		}
		if err := f.c.Recover(ctx, f.plan.LinkID); !errors.Is(err, lost) {
			t.Fatalf("ambiguous cleanup: %v", err)
		}
		f.transport.hook, f.transport.calls = nil, nil
		if err := postgresCoordinator(f, NewPostgresStore(pool)).Recover(ctx, f.plan.LinkID); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, f, "revoke exit")
		ids, err = restarted.RecoverableLinks(ctx, f.now, 10)
		if err != nil || len(ids) != 0 {
			t.Fatalf("completed cleanup still pending: %v: %v", ids, err)
		}
	})

	t.Run("database fences stale transitions and reused plans", func(t *testing.T) {
		f := postgresFixture(t, store, 43)
		old := postgresRecord(t, f.plan)
		err := store.WithLink(ctx, f.plan.LinkID, func(j Journal) error {
			wantStale := func(r Record) {
				t.Helper()
				if err := j.Save(ctx, r); !errors.Is(err, ErrStaleRevision) {
					t.Fatalf("unexpected acceptance: revision=%s state=%s error=%v", r.Plan.Revision, r.Status, err)
				}
			}
			save := func(r Record) {
				t.Helper()
				if err := j.Save(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			removed := old
			removed.Status, removed.EntryRevoked, removed.ExitRevoked = Revoked, true, true
			wantStale(removed)
			save(old)
			changed := old.Plan
			changed.ValidUntil = changed.ValidUntil.Add(-time.Nanosecond)
			wantStale(postgresRecord(t, changed))
			newer := old.Plan
			newer.Revision = "2"
			wantStale(postgresRecord(t, newer))
			progress := old
			progress.Status, progress.EntryRevoked = Revoking, true
			save(progress)
			wantStale(old)
			progress.EntryRevoked = false
			wantStale(progress)
			save(removed)
			wantStale(old)
			replaced := newer
			replaced.Entry.NodeID = uuid.UUID{15: 88}
			wantStale(postgresRecord(t, replaced))
			save(postgresRecord(t, newer))
			wantStale(removed)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.c.Recover(ctx, f.plan.LinkID); err != nil {
			t.Fatal(err)
		}
	})
}

func postgresFixture(t *testing.T, store *PostgresStore, link byte) *fixture {
	t.Helper()
	f := newFixture(t)
	f.plan.LinkID = uuid.UUID{15: link}
	f.plan.ValidUntil = f.plan.ValidUntil.Add(-219 * time.Nanosecond)
	f.c = postgresCoordinator(f, store)
	return f
}

func postgresCoordinator(f *fixture, store *PostgresStore) *Coordinator {
	return New(store, f.transport, f.inspect, func() time.Time { return f.now })
}

func postgresRecord(t *testing.T, plan wire.NativeGREPlan) Record {
	t.Helper()
	digest, err := plan.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return Record{Status: Applying, Plan: plan, PlanSHA256: digest}
}
