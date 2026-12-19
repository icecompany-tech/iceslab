package statspoll

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestConcurrentClaimLeaseExpiryProtectsNewLease exercises the ownership
// fence independently of accounting rows: two callers may claim a node only
// once, an expired lease can be replaced, and a late operation from the old
// claim must not release or finish the replacement.
func TestConcurrentClaimLeaseExpiryProtectsNewLease(t *testing.T) {
	dsn := os.Getenv("STATSPOLL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated postgres")
	}
	t.Cleanup(func() { db.Close() })

	nodeID := uuid.New()
	name := "statspoll-lease-" + nodeID.String()
	if _, err = db.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
		VALUES($1,$2,$3,$4,now())`, nodeID, name, name+".invalid", []byte("statspoll-lease")); err != nil {
		t.Fatal("insert synthetic node")
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := db.Exec(cleanupCtx, "DELETE FROM node_stats_poll_cursors WHERE node_id=$1", nodeID); err != nil {
			t.Error("remove synthetic poll cursor")
		}
		if _, err := db.Exec(cleanupCtx, "DELETE FROM nodes WHERE id=$1", nodeID); err != nil {
			t.Error("remove synthetic node")
		}
	})

	w := NewWriter(db)
	scheduled := time.Now().UTC().Truncate(time.Millisecond)
	type result struct {
		claim *Claim
		err   error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claim, err := w.Claim(ctx, nodeID, &scheduled)
			results <- result{claim: claim, err: err}
		}()
	}
	wg.Wait()
	close(results)

	var first *Claim
	for got := range results {
		if got.err != nil {
			t.Fatalf("concurrent claim: %v", got.err)
		}
		if got.claim == nil {
			continue
		}
		if first != nil {
			t.Fatal("two concurrent claims acquired one node")
		}
		first = got.claim
	}
	if first == nil {
		t.Fatal("concurrent claims acquired no lease")
	}

	if _, err = db.Exec(ctx, `UPDATE node_stats_poll_cursors
		SET lease_until=clock_timestamp()-interval '1 second' WHERE node_id=$1`, nodeID); err != nil {
		t.Fatal("expire synthetic lease")
	}
	second, err := w.Claim(ctx, nodeID, &scheduled)
	if err != nil || second == nil {
		t.Fatalf("replacement claim: %v", err)
	}
	if second.Token == first.Token {
		t.Fatal("replacement reused the expired lease token")
	}

	// A delayed worker must be harmless after ownership changed.
	if err = w.Release(ctx, *first); err != nil {
		t.Fatal("late release: ", err)
	}
	var owns bool
	if err = db.QueryRow(ctx, `SELECT lease_token=$1 FROM node_stats_poll_cursors WHERE node_id=$2`, second.Token, nodeID).Scan(&owns); err != nil || !owns {
		t.Fatalf("late release cleared replacement lease: %v", err)
	}

	sample := Sample{At: scheduled, StartedAt: scheduled, FinishedAt: scheduled, MultiplierTenths: 10}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("begin stale apply")
	}
	stale, err := w.Apply(ctx, tx, *first, sample, nil)
	if err != nil || stale != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("late apply was accepted: state=%v err=%v", stale, err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal("commit stale apply")
	}
	if err = db.QueryRow(ctx, `SELECT lease_token=$1 FROM node_stats_poll_cursors WHERE node_id=$2`, second.Token, nodeID).Scan(&owns); err != nil || !owns {
		t.Fatalf("late apply cleared replacement lease: %v", err)
	}

	tx, err = db.Begin(ctx)
	if err != nil {
		t.Fatal("begin replacement apply")
	}
	state, err := w.Apply(ctx, tx, *second, sample, nil)
	if err != nil || state == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("replacement apply: state=%v err=%v", state, err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal("commit replacement apply")
	}
	var released, finished bool
	if err = db.QueryRow(ctx, `SELECT lease_token IS NULL, observation_id=$1
		FROM node_stats_poll_cursors WHERE node_id=$2`, second.Token, nodeID).Scan(&released, &finished); err != nil {
		t.Fatal("read finished cursor")
	}
	if !released || !finished {
		t.Fatal("replacement claim did not finish exactly once")
	}

	if late, err := w.Claim(ctx, nodeID, &scheduled); err != nil || late != nil {
		if err != nil {
			t.Fatal("claim after finished replacement: ", err)
		}
		t.Fatal("finished scheduled observation was claimed again")
	}
}
