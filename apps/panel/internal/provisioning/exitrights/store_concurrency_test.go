package exitrights

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testReplayExpiryAfterLock(t *testing.T, pool *pgxpool.Pool, input LeaseRequest, lease Lease) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	var locked int
	if err := gate.QueryRow(ctx, `SELECT 1 FROM panel.exit_leases WHERE id = $1 FOR UPDATE`, lease.ID).Scan(&locked); err != nil {
		t.Fatal(err)
	}

	// Advance the store clock only once PostgreSQL confirms the replay is waiting.
	var expired atomic.Bool
	store := NewStore(pool)
	store.now = func() time.Time {
		if expired.Load() {
			return lease.ExpiresAt
		}
		return input.Now
	}
	result := make(chan error, 1)
	go func() {
		_, err := store.Reserve(ctx, input)
		result <- err
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := gate.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid))
		)`).Scan(&waiting)
		if err != nil {
			t.Fatalf("observe replay lock wait: %v", err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("replay returned before waiting for row lock: %v", err)
		case <-ctx.Done():
			t.Fatal("replay did not wait for the locked lease")
		case <-ticker.C:
		}
	}
	expired.Store(true)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrExpired) {
		t.Fatalf("replay expired while waiting for row lock: got %v, want ErrExpired", err)
	}
}

func TestExitLeaseFirstSaleRacePostgres(t *testing.T) {
	const dbName = "iceslab_exit_race_test"
	dsn := os.Getenv("ICESLAB_EXIT_RACE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_EXIT_RACE_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+dbName || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		t.Fatal("expected a dedicated loopback iceslab_exit_race_test URL without options")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != dbName {
		t.Fatal("invalid exit race connection configuration")
	}
	// Each worker keeps a single PostgreSQL backend so we can observe its
	// actual lock wait independently of the Go scheduler.
	cfg.MaxConns = 1
	open := func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		pool, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
		if err != nil {
			t.Fatal("cannot open exit race test pool")
		}
		return pool
	}
	observer := open(t)
	defer observer.Close()
	var fresh bool
	err = observer.QueryRow(ctx, `SELECT inet_server_addr() = '127.0.0.1'::inet
        AND current_database() = $1 AND to_regclass('public.users') IS NULL
        AND to_regnamespace('panel') IS NULL
        AND NOT EXISTS (SELECT 1 FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, dbName).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing to bootstrap anything except a fresh, dedicated loopback database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap exit race stand: %v", err)
	}

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{"same_public_ip", "dedicated_vs_personal"} {
		t.Run(name, func(t *testing.T) {
			var inputs [2]LeaseRequest
			for i, suffix := range []string{"-a", "-b"} {
				key := name + suffix
				req := leaseTestInput(key, "user-"+key, now)
				req.Candidate = testCandidate(key, req.Request.PoolID, ScopePersonal)
				req.Candidate.OwnerID = req.Request.UserID
				req.Request.ACL.PersonalIDs = boolSet(key)
				inputs[i] = req
			}
			if name == "same_public_ip" {
				inputs[1].Candidate.PublicIP = inputs[0].Candidate.PublicIP
			} else {
				inputs[0].Candidate.Scope = ScopeDedicated
				inputs[0].Request.ACL.PersonalIDs = nil
				inputs[0].Request.ACL.DedicatedNodeIDs = boolSet(inputs[0].Candidate.NodeID)
				inputs[1].Candidate.NodeID = inputs[0].Candidate.NodeID
			}
			var before int
			if err := observer.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases").Scan(&before); err != nil {
				t.Fatal(err)
			}
			winner, lease := raceFirstSale(t, observer, [2]*pgxpool.Pool{open(t), open(t)}, inputs)

			// Both worker pools are closed. Inspect committed data before
			// replay so a fresh Reserve cannot mask a missing original row.
			restarted := open(t)
			defer restarted.Close()
			verify := func() {
				t.Helper()
				req := inputs[winner]
				var intact bool
				err := restarted.QueryRow(ctx, `SELECT
                    (SELECT count(*) FROM panel.exit_leases) = $1
                    AND (SELECT count(*) FROM panel.exit_lease_node_locks) = $1
                    AND NOT EXISTS (SELECT FROM panel.exit_lease_receipts)
                    AND NOT EXISTS (SELECT FROM panel.exit_lease_cleanups)
                    AND NOT EXISTS (SELECT FROM panel.exit_leases WHERE operation_key = $2)
                    AND EXISTS (
                        SELECT FROM panel.exit_leases l JOIN panel.exit_lease_node_locks n
                        ON n.lease_id = l.id AND n.node_id = l.node_id
                        WHERE l.id = $3 AND l.operation_key = $4 AND l.user_id = $5 AND l.owner_id = $5
                        AND l.candidate_id = $6 AND l.node_id = $7 AND host(l.public_ip) = $8
                        AND l.resource_scope = $9 AND n.dedicated = $10
                        AND l.state = 'reserved' AND l.version = 1 AND l.external_ip IS NULL)`,
					before+1, inputs[1-winner].OperationKey, lease.ID, req.OperationKey, req.Request.UserID,
					req.Candidate.ID, req.Candidate.NodeID, req.Candidate.PublicIP, req.Candidate.Scope, req.Candidate.Scope == ScopeDedicated).Scan(&intact)
				if err != nil || !intact {
					t.Fatalf("expected exactly one complete reservation and no loser residue: %v", err)
				}
			}
			verify()
			store := newLeaseStoreAt(restarted, now)
			replay, err := store.Reserve(ctx, inputs[winner])
			if err != nil || replay.ID != lease.ID || replay.Version != lease.Version || replay.UserID != inputs[winner].Request.UserID || replay.State != LeaseReserved {
				t.Fatalf("winner was not durable across store restart: %v", err)
			}
			if _, err := store.Reserve(ctx, inputs[1-winner]); !errors.Is(err, ErrLeaseConflict) {
				t.Fatalf("loser replay must conflict: %v", err)
			}
			verify()
			t.Log("one durable owner, replay idempotent, loser refused, no partial reservation")
		})
	}
}

func raceFirstSale(t *testing.T, observer *pgxpool.Pool, clients [2]*pgxpool.Pool, inputs [2]LeaseRequest) (int, Lease) {
	t.Helper()
	defer clients[0].Close()
	defer clients[1].Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var pids [2]int32
	for i, pool := range clients {
		if err := pool.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pids[i]); err != nil {
			t.Fatal(err)
		}
	}
	gate, err := observer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	// SHARE allows SELECT FOR UPDATE on the empty key but holds back INSERT.
	// A second sale may queue behind the first one's node advisory lock.
	if _, err := gate.Exec(ctx, "LOCK TABLE panel.exit_leases IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		index int
		lease Lease
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, len(clients))
	for i, pool := range clients {
		go func() {
			<-start
			lease, err := newLeaseStoreAt(pool, inputs[i].Now).Reserve(ctx, inputs[i])
			results <- result{i, lease, err}
		}()
	}
	close(start)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := gate.QueryRow(ctx, `SELECT count(DISTINCT pid) = 2 AND bool_or(pg_backend_pid() = ANY(pg_blocking_pids(pid)))
            FROM pg_locks WHERE NOT granted AND pid IN ($1, $2)`, pids[0], pids[1]).Scan(&waiting)
		if err != nil {
			t.Fatalf("observe first-sale lock waits: %v", err)
		}
		if waiting {
			break
		}
		select {
		case early := <-results:
			t.Fatalf("client %d returned before the sales overlapped: %v", early.index, early.err)
		case <-ctx.Done():
			t.Fatal("both sales must be blocked in PostgreSQL before either may commit")
		case <-ticker.C:
		}
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.lease.State != LeaseReserved || winner.lease.Version != 1 || loser.err == nil || loser.lease.ID != "" {
		t.Fatalf("expected one reservation and one refusal, got %v and %v", winner.err, loser.err)
	}
	if !errors.Is(loser.err, ErrLeaseConflict) {
		// Still inspect the committed state if the store leaked a database error.
		t.Errorf("expected ErrLeaseConflict for losing sale: %v", loser.err)
	}
	return winner.index, winner.lease
}
