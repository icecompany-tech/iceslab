package app

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
)

func TestHealthGeoRecoveryRiver(t *testing.T) {
	dsn := os.Getenv("ICESLAB_GEO_RECOVERY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated iceslab_geo_recovery_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Port() == "" || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_geo_recovery_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected isolated iceslab_geo_recovery_test on IPv4 loopback")
	}
	dsn += "?sslmode=disable"
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_geo_recovery_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a direct loopback PostgreSQL connection")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "..", "panel-backend", "prisma", "migrations")), logger); err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open geo recovery fixture")
	}
	defer db.Close()
	if err := membership.Migrate(ctx, db, logger); err != nil {
		t.Fatal("migrate membership queue")
	}
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire geo recovery fixture guard")
	}
	defer guard.Release()
	var locked bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.geo.recovery.fixture',0))").Scan(&locked); err != nil || !locked {
		t.Fatal("could not reserve geo recovery fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.geo.recovery.fixture',0))")
	}()
	var empty bool
	if err := guard.QueryRow(ctx, `
		SELECT current_database()='iceslab_geo_recovery_test'
		   AND NOT EXISTS (SELECT 1 FROM nodes)
		   AND NOT EXISTS (SELECT 1 FROM panel.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("geo recovery fixture is not empty")
	}

	nodeID := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'127.0.0.1:1','online','fixture',now())`, nodeID, "geo-recovery-"+nodeID.String()[:8]); err != nil {
		t.Fatal("insert geo recovery node")
	}
	defer func() {
		cleanupCtx, cleanup := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanup()
		if _, err := db.Exec(cleanupCtx, "DELETE FROM panel.river_job WHERE args->>'nodeId'=$1", nodeID.String()); err != nil {
			t.Errorf("cleanup geo recovery jobs: %v", err)
		}
		if _, err := db.Exec(cleanupCtx, "DELETE FROM nodes WHERE id=$1", nodeID); err != nil {
			t.Errorf("cleanup geo recovery node: %v", err)
		}
	}()

	queue, err := membership.NewQueue(db, logger)
	if err != nil {
		t.Fatal("create membership queue")
	}
	runtime := &standScheduleRuntime{pool: db, writers: &operatorWriters{nodes: queue}, logger: logger}
	nodes := fleet.NewNodes(db)
	poll := func() fleet.PollNode {
		t.Helper()
		rows, err := nodes.PollNodes(ctx)
		if err != nil || len(rows) != 1 || rows[0].ID != nodeID {
			t.Fatalf("poll node snapshot: rows=%d err=%v", len(rows), err)
		}
		return rows[0]
	}
	readState := func() (int64, int64, int) {
		t.Helper()
		var desired, applied int64
		var jobs int
		if err := db.QueryRow(ctx, "SELECT desired_revision,applied_revision,(SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1) FROM nodes WHERE id::text=$1", nodeID.String()).Scan(&desired, &applied, &jobs); err != nil {
			t.Fatal("read geo recovery state")
		}
		return desired, applied, jobs
	}
	base := poll()
	desired, applied, jobs := readState()
	if desired != applied || jobs != 0 {
		t.Fatalf("unexpected initial state: desired=%d applied=%d jobs=%d", desired, applied, jobs)
	}
	falseHealth := &fleet.PollHealth{Status: "ok", Cores: []fleet.PollAdapter{}, GeoRestorePending: false}
	if err := runtime.recordHealth(ctx, base, falseHealth, nil); err != nil {
		t.Fatal("record control health")
	}
	desired, applied, jobs = readState()
	if desired != applied || jobs != 0 {
		t.Fatalf("false GeoRestorePending changed state: desired=%d applied=%d jobs=%d", desired, applied, jobs)
	}
	trueHealth := &fleet.PollHealth{Status: "ok", Cores: []fleet.PollAdapter{}, GeoRestorePending: true}
	desiredBeforeStale, appliedBeforeStale, jobsBeforeStale := readState()
	if err := runtime.recordHealth(ctx, base, trueHealth, nil); err != nil {
		t.Fatal("stale health poll failed")
	}
	desiredAfterStale, appliedAfterStale, jobsAfterStale := readState()
	if desiredAfterStale != desiredBeforeStale || appliedAfterStale != appliedBeforeStale || jobsAfterStale != jobsBeforeStale {
		t.Fatalf("stale xmin poll changed state: before=%d/%d/%d after=%d/%d/%d", desiredBeforeStale, appliedBeforeStale, jobsBeforeStale, desiredAfterStale, appliedAfterStale, jobsAfterStale)
	}
	if err := runtime.recordHealth(ctx, poll(), trueHealth, nil); err != nil {
		t.Fatal("record Geo restore health")
	}
	desired, applied, jobs = readState()
	if desired != applied+1 || jobs != 1 {
		t.Fatalf("Geo restore did not queue one push: desired=%d applied=%d jobs=%d", desired, applied, jobs)
	}
	staleAddress := poll()
	if _, err := db.Exec(ctx, "UPDATE nodes SET address='127.0.0.1:2' WHERE id=$1", nodeID); err != nil {
		t.Fatal("change synthetic node address")
	}
	if err := runtime.recordHealth(ctx, staleAddress, trueHealth, nil); err != nil {
		t.Fatal("stale address poll failed")
	}
	desiredAfterAddress, appliedAfterAddress, jobsAfterAddress := readState()
	if desiredAfterAddress != desired || appliedAfterAddress != applied || jobsAfterAddress != jobs {
		t.Fatalf("stale address poll changed state: before=%d/%d/%d after=%d/%d/%d", desired, applied, jobs, desiredAfterAddress, appliedAfterAddress, jobsAfterAddress)
	}
	if err := runtime.recordHealth(ctx, poll(), trueHealth, nil); err != nil {
		t.Fatal("repeat Geo restore health")
	}
	desiredAgain, appliedAgain, jobsAgain := readState()
	if desiredAgain != desired || appliedAgain != applied || jobsAgain != 1 {
		t.Fatalf("repeated Geo restore duplicated work: first=%d/%d/%d second=%d/%d/%d", desired, applied, jobs, desiredAgain, appliedAgain, jobsAgain)
	}
}
