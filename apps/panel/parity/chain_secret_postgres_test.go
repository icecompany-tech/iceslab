package parity_test

import (
	"bytes"
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
)

func TestEnsureNodeChainSecretConcurrentFixture(t *testing.T) {
	dsn := os.Getenv("MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !membershipJobsLoopback(cfg.ConnConfig.Host) || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated loopback PostgreSQL fixture")
	}
	const application = "iceslab-inbound-sync-fixture"
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open chain-secret fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire chain-secret guard")
	}
	defer guard.Release()
	var empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&empty); err != nil || !empty {
		t.Fatal("could not reserve chain-secret fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()
	if err := guard.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes)
		AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM keygen_ca)
		AND NOT EXISTS(SELECT FROM panel.river_job)
		AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database()
		  AND backend_type='client backend' AND application_name IS DISTINCT FROM $1)`, application).Scan(&empty); err != nil || !empty {
		t.Fatal("chain-secret fixture is not empty")
	}
	node, deleted := uuid.New(), uuid.New()
	if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'chain-secret-live','127.0.0.1:31101','online','fixture',now()),($2,'chain-secret-deleted','127.0.0.1:31102','online','fixture',now())", node, deleted); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE nodes SET deleted_at=now() WHERE id=$1", deleted); err != nil {
		t.Fatal(err)
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		if _, err := db.Exec(clean, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{node, deleted}); err != nil {
			t.Errorf("chain-secret fixture cleanup failed")
		}
		if err := db.QueryRow(clean, "SELECT NOT EXISTS(SELECT FROM nodes WHERE id=ANY($1::uuid[]))", []uuid.UUID{node, deleted}).Scan(&empty); err != nil || !empty {
			t.Errorf("chain-secret fixture residue check failed")
		}
	}()

	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := db.Acquire(ctx)
			if err != nil {
				errs <- err
				return
			}
			defer conn.Release()
			errs <- provision.EnsureNodeChainSecret(ctx, conn, node)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first []byte
	if err := db.QueryRow(ctx, "SELECT chain_secret FROM nodes WHERE id=$1", node).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 {
		t.Fatalf("chain secret length = %d, want 32", len(first))
	}
	for range 4 {
		conn, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := provision.EnsureNodeChainSecret(ctx, conn, node); err != nil {
			conn.Release()
			t.Fatal(err)
		}
		conn.Release()
	}
	var repeated []byte
	if err := db.QueryRow(ctx, "SELECT chain_secret FROM nodes WHERE id=$1", node).Scan(&repeated); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, repeated) {
		t.Fatal("repeated ensure replaced the existing chain secret")
	}
	conn, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := provision.EnsureNodeChainSecret(ctx, conn, deleted); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	conn.Release()
	var deletedSecret []byte
	if err := db.QueryRow(ctx, "SELECT chain_secret FROM nodes WHERE id=$1", deleted).Scan(&deletedSecret); err != nil {
		t.Fatal(err)
	}
	if deletedSecret != nil {
		t.Fatal("deleted node received a chain secret")
	}
}
