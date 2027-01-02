package exitrights

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestSharedExitConflictPostgres(t *testing.T) {
	const database = "iceslab_shared_conflict_test"
	dsn := os.Getenv("ICESLAB_SHARED_CONFLICT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_SHARED_CONFLICT_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Path != "/"+database || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		t.Fatal("expected a dedicated loopback database URL without options")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("expected an explicit loopback TCP port")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database || int(cfg.ConnConfig.Port) != port {
		t.Fatal("invalid shared conflict connection configuration")
	}
	cfg.MaxConns = 1
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal("cannot open shared conflict database")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database() = $1
 AND inet_server_addr() = '127.0.0.1'::inet AND inet_server_port() = $2
 AND to_regnamespace('panel') IS NULL
 AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, database, port).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a nonempty or unexpected shared conflict database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	for _, scope := range []Scope{ScopePersonal, ScopeDedicated} {
		t.Run(string(scope), func(t *testing.T) {
			t.Run("private_first_until_release", func(t *testing.T) {
				shared, private := sharedConflictPair("release-"+string(scope), scope, now)
				testSharedAfterRelease(t, pool, shared, private)
			})
			t.Run("catalog_first", func(t *testing.T) {
				shared, private := sharedConflictPair("catalog-"+string(scope), scope, now)
				if err := configureConflictPool(ctx, NewStore(pool), shared); err != nil {
					t.Fatal(err)
				}
				if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, private); !errors.Is(err, ErrLeaseConflict) {
					t.Fatalf("reservation after shared catalog: %v", err)
				}
				verifyConflictWinner(t, pool, shared, private, true)
			})
			for _, first := range []string{"catalog", "private"} {
				t.Run("race_"+first+"_first", func(t *testing.T) {
					shared, private := sharedConflictPair("race-"+first+"-"+string(scope), scope, now)
					raceSharedExit(t, pool, shared, private, first == "catalog")
				})
			}
		})
	}
	t.Run("separate_addresses_same_node", func(t *testing.T) {
		for _, first := range []string{"private", "catalog"} {
			shared, private := sharedConflictPair("independent-"+first, ScopePersonal, now)
			private.Candidate.NodeID = shared.NodeID
			private.Candidate.PublicIP = testCandidate("distinct-"+first, "pool", ScopePersonal).PublicIP
			store := newLeaseStoreAt(pool, now)
			if first == "catalog" {
				if err := configureConflictPool(ctx, store, shared); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.Reserve(ctx, private); err != nil {
				t.Fatal(err)
			}
			if first == "private" {
				if err := configureConflictPool(ctx, store, shared); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	t.Run("rejected_catalog_replacement_is_atomic", func(t *testing.T) {
		current := testCandidate("a-existing", "edit", ScopeShared)
		store := sharedFixtureStore(pool)
		store.now = func() time.Time { return now }
		if err := configureConflictPool(ctx, store, current); err != nil {
			t.Fatal(err)
		}
		req := testSharedRequest("retained", current.PoolID, "base")
		assigned, err := store.AssignShared(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		before, err := store.ReadSharedPool(ctx, current.PoolID)
		if err != nil {
			t.Fatal(err)
		}
		overlap, private := sharedConflictPair("z-edit", ScopePersonal, now)
		overlap.PoolID = current.PoolID
		if _, err := store.Reserve(ctx, private); err != nil {
			t.Fatal(err)
		}
		// The old candidate and assignment must survive even if the conflict
		// is discovered only when the last replacement row is inserted.
		policy := SharedPoolPolicy{PoolID: current.PoolID, Defaults: SharedLimits{Soft: 25, Hard: 50}}
		if _, err := store.ConfigureSharedPool(ctx, current.PoolID, before.Revision, []Candidate{current, overlap}, []Request{req}, policy); !errors.Is(err, ErrLeaseConflict) {
			t.Fatalf("expected conflict adding a private IP to an existing pool: %v", err)
		}
		after, err := NewStore(pool).ReadSharedPool(ctx, current.PoolID)
		if err != nil || after.Revision != before.Revision || len(after.Candidates) != 1 || len(before.Candidates) != 1 ||
			after.Candidates[0] != before.Candidates[0] || len(after.Assignments) != 1 || after.Assignments[0] != assigned {
			t.Fatalf("failed pool update discarded committed state: %v", err)
		}
	})
	t.Run("two_pools_same_ip", func(t *testing.T) {
		left := testCandidate("pool-a-address", "pool-a", ScopeShared)
		right := testCandidate("pool-b-address", "pool-b", ScopeShared)
		right.PublicIP = left.PublicIP
		if err := configureConflictPool(ctx, NewStore(pool), left); err != nil {
			t.Fatal(err)
		}
		if err := configureConflictPool(ctx, NewStore(pool), right); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected duplicate shared IP refusal: %v", err)
		}
		state, err := NewStore(pool).ReadSharedPool(ctx, left.PoolID)
		if err != nil || len(state.Candidates) != 1 || state.Candidates[0].ID != left.ID || state.Candidates[0].PublicIP != left.PublicIP {
			t.Fatalf("original shared address lost: %v", err)
		}
		right.PublicIP = testCandidate("free", "pool-b", ScopeShared).PublicIP
		if err := configureConflictPool(ctx, NewStore(pool), right); err != nil {
			t.Fatalf("retry after duplicate with different IP: %v", err)
		}
	})
}

func sharedConflictPair(key string, scope Scope, now time.Time) (Candidate, LeaseRequest) {
	shared := testCandidate(key+"-shared", key+"-pool", ScopeShared)
	private := leaseTestInput(key, key+"-owner", now)
	private.Candidate = testCandidate(key+"-private", private.Request.PoolID, scope)
	private.Candidate.OwnerID = private.Request.UserID
	private.Candidate.Capacity = 1
	if scope == ScopeDedicated {
		// A different IP still overlaps an exclusive node.
		private.Candidate.NodeID = shared.NodeID
		private.Request.ACL.DedicatedNodeIDs = boolSet(shared.NodeID)
		private.Request.ACL.PersonalIDs = nil
	} else {
		// A different node can expose the same public address behind NAT.
		private.Candidate.PublicIP = shared.PublicIP
		private.Request.ACL.PersonalIDs = boolSet(private.Candidate.ID)
	}
	return shared, private
}

func configureConflictPool(ctx context.Context, s *Store, c Candidate) error {
	policy := SharedPoolPolicy{PoolID: c.PoolID, Defaults: SharedLimits{Soft: 50, Hard: 100}}
	_, err := s.ConfigureSharedPool(ctx, c.PoolID, 0, []Candidate{c}, nil, policy)
	return err
}

func testSharedAfterRelease(t *testing.T, pool *pgxpool.Pool, shared Candidate, private LeaseRequest) {
	t.Helper()
	ctx := t.Context()
	store := newLeaseStoreAt(pool, private.Now)
	lease, err := store.Reserve(ctx, private)
	if err != nil {
		t.Fatal(err)
	}
	blocked := func(stage string) {
		t.Helper()
		if err := configureConflictPool(ctx, NewStore(pool), shared); !errors.Is(err, ErrLeaseConflict) {
			t.Fatalf("catalog admitted or wrong refusal at %s: %v", stage, err)
		}
	}
	blocked("reserved")
	lease, err = store.Revoke(ctx, LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version})
	if err != nil || lease.State != LeaseWithdrawing {
		t.Fatalf("withdrawal: %v", err)
	}
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		lease, err = store.Cleanup(ctx, CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP, Side: side, SessionsClosed: true, ForwardsClosed: true, At: private.Now})
		if err != nil {
			t.Fatal(err)
		}
		blocked(string(side))
	}
	if lease.State != LeaseQuarantine || !lease.QuarantineUntil.Equal(private.Now.Add(private.Quarantine)) {
		t.Fatal("missing quarantine")
	}
	release := LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Now: lease.QuarantineUntil}
	if _, err := newLeaseStoreAt(pool, lease.QuarantineUntil.Add(-time.Microsecond)).Release(ctx, release); !errors.Is(err, ErrLeaseState) {
		t.Fatalf("early release: %v", err)
	}
	blocked("before explicit release")
	if _, err := newLeaseStoreAt(pool, lease.QuarantineUntil).Release(ctx, release); err != nil {
		t.Fatal(err)
	}
	if err := configureConflictPool(ctx, NewStore(pool), shared); err != nil {
		t.Fatalf("shared slot unavailable after release: %v", err)
	}
}

// Hold the first writer at the target table until PostgreSQL observes a
// second writer waiting on it. Launching two goroutines alone does not prove
// that their database transactions ever overlapped.
func raceSharedExit(t *testing.T, observer *pgxpool.Pool, shared Candidate, private LeaseRequest, catalogFirst bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var workers [2]*pgxpool.Pool
	var pids [2]int32
	for i := range workers {
		client, err := pgxpool.NewWithConfig(ctx, observer.Config())
		if err != nil {
			t.Fatal("cannot open shared race connection")
		}
		defer client.Close()
		if err := client.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pids[i]); err != nil {
			t.Fatal(err)
		}
		workers[i] = client
	}
	gate, err := observer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if catalogFirst {
		_, err = gate.Exec(ctx, "LOCK TABLE panel.shared_exit_candidates IN SHARE MODE")
	} else {
		_, err = gate.Exec(ctx, "LOCK TABLE panel.exit_leases IN SHARE MODE")
	}
	if err != nil {
		t.Fatal(err)
	}
	channels := [2]chan error{make(chan error, 1), make(chan error, 1)}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for i, worker := range workers {
		go func() {
			store := newLeaseStoreAt(worker, private.Now)
			if (i == 0) == catalogFirst {
				channels[i] <- configureConflictPool(ctx, store, shared)
				return
			}
			_, err := store.Reserve(ctx, private)
			channels[i] <- err
		}()
		for {
			var waiting bool
			if err := gate.QueryRow(ctx, `SELECT (CASE WHEN $1::int = 0 THEN pg_backend_pid() ELSE $2::int END) = ANY(pg_blocking_pids($3::int))`, i, pids[0], pids[i]).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case err := <-channels[i]:
				t.Fatalf("writer %d finished before overlap: %v", i, err)
			case <-ctx.Done():
				t.Fatal("both writers must wait on the database before first commit")
			case <-ticker.C:
			}
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := <-channels[0], <-channels[1]
	if first != nil || !errors.Is(second, ErrLeaseConflict) {
		t.Fatalf("expected first writer to commit and second to conflict, got %v and %v", first, second)
	}
	verifyConflictWinner(t, observer, shared, private, catalogFirst)
}

func verifyConflictWinner(t *testing.T, pool *pgxpool.Pool, shared Candidate, private LeaseRequest, catalogWon bool) {
	t.Helper()
	var catalog, slot, lease, nodeLock bool
	err := pool.QueryRow(t.Context(), `SELECT
 EXISTS (SELECT FROM panel.shared_exit_pools WHERE pool_id=$1),
 EXISTS (SELECT FROM panel.shared_exit_candidates WHERE pool_id=$1 AND candidate_id=$2 AND host(public_ip)=$3),
 EXISTS (SELECT FROM panel.exit_leases WHERE operation_key=$4 AND state='reserved'),
 EXISTS (SELECT FROM panel.exit_lease_node_locks n JOIN panel.exit_leases l ON l.id=n.lease_id WHERE l.operation_key=$4 AND n.node_id=$5)`,
		shared.PoolID, shared.ID, shared.PublicIP, private.OperationKey, private.Candidate.NodeID).Scan(&catalog, &slot, &lease, &nodeLock)
	if err != nil || catalog != catalogWon || slot != catalogWon || lease == catalogWon || nodeLock == catalogWon {
		t.Fatalf("inconsistent winner or partial state: catalog=%t slot=%t lease=%t node=%t err=%v", catalog, slot, lease, nodeLock, err)
	}
}
