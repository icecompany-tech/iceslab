package exitrights

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The store tests own all synthetic requests. No production store trusts
// these request fields without its transaction-bound authorization reader.
func sharedFixtureStore(pool *pgxpool.Pool) *Store {
	return NewStore(pool).WithSharedAuthorization(func(context.Context, pgx.Tx, Request) error { return nil })
}

func testSharedAuthorizationWindow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	t.Run("grant withdrawn while waiting for pool lock", func(t *testing.T) {
		const id = "auth-window"
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		c := testCandidate("auth-address", id, ScopeShared)
		policy := SharedPoolPolicy{PoolID: id, Defaults: SharedLimits{Soft: 1, Hard: 2}}
		state, err := NewStore(pool).ConfigureSharedPool(ctx, id, 0, []Candidate{c}, nil, policy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "CREATE TABLE public.test_shared_auth (allowed boolean NOT NULL); INSERT INTO public.test_shared_auth VALUES (true)"); err != nil {
			t.Fatal(err)
		}
		for _, limit := range []struct {
			size int
			wait time.Duration
		}{{26, time.Second}, {1, time.Microsecond}, {0, time.Second}, {1, time.Second + time.Nanosecond}} {
			if _, err := NewStore(pool).CommitRecoveryBatch(ctx, SharedPreview{PoolID: id, Revision: state.Revision}, nil, limit.size, limit.wait); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("unsafe recovery rate: %v", err)
			}
		}
		request := testSharedRequest("auth-user", id, "auth-product")
		workerConfig := pool.Config()
		workerConfig.MaxConns = 1
		worker, err := pgxpool.NewWithConfig(ctx, workerConfig)
		if err != nil {
			t.Fatal("cannot open isolated worker")
		}
		defer worker.Close()
		var pid int32
		if err := worker.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		secured := NewStore(worker).WithSharedAuthorization(func(ctx context.Context, tx pgx.Tx, r Request) error {
			var allowed bool
			if err := tx.QueryRow(ctx, "SELECT allowed FROM public.test_shared_auth FOR SHARE").Scan(&allowed); err != nil {
				return err
			}
			if !allowed || r.UserID != request.UserID {
				return ErrNoAccess
			}
			return nil
		})
		gate, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = gate.Rollback(ctx) }()
		if _, err := gate.Exec(ctx, "SELECT pool_id FROM panel.shared_exit_pools WHERE pool_id=$1 FOR UPDATE", id); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := secured.AssignShared(ctx, request); done <- err }()
		for {
			var waiting bool
			if err := gate.QueryRow(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1))", pid).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("admission completed without a lock: %v", err)
			case <-ctx.Done():
				t.Fatal("no overlapping transactions")
			case <-time.After(10 * time.Millisecond):
			}
		}
		if _, err := gate.Exec(ctx, "UPDATE public.test_shared_auth SET allowed=false"); err != nil {
			t.Fatal(err)
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, ErrNoAccess) {
			t.Fatalf("stale grant: %v", err)
		}
		after, err := secured.ReadSharedPool(ctx, id)
		if err != nil || after.Revision != state.Revision || len(after.Assignments) != 0 {
			t.Fatal("denial mutated reservations")
		}
		if _, err := pool.Exec(ctx, "UPDATE public.test_shared_auth SET allowed=true"); err != nil {
			t.Fatal(err)
		}
		if _, err := secured.AssignShared(ctx, request); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, "UPDATE public.test_shared_auth SET allowed=false"); err != nil {
			t.Fatal(err)
		}
		if _, err := secured.AssignShared(ctx, request); !errors.Is(err, ErrNoAccess) {
			t.Fatalf("existing slot bypassed authorization: %v", err)
		}
	})
}
