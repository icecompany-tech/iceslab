package coreinstall

import (
	"context"
	"errors"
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
)

func TestCoreInstallReplayPostgres(t *testing.T) {
	const database = "iceslab_core_install_test"
	dsn := os.Getenv("ICESLAB_CORE_INSTALL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 core-install database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/"+database || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("requires the dedicated loopback core-install database without query")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("unexpected core-install database configuration")
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open core-install database")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL AND to_regnamespace('panel_scheduler') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a nonempty or foreign core-install database")
	}
	logger := slog.New(slog.DiscardHandler)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "..", "db", "migrations")), logger); err != nil {
		t.Fatal("bootstrap core-install database")
	}

	nodeID := uuid.MustParse("00000000-0000-4000-8000-000000000301")
	address := nodeID.String() + ".invalid"
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,domain,country_code,max_users,heartbeat_secret,updated_at)
		VALUES($1,$2,$3,$3,'NL',7,'fixture',now())`, nodeID, "replay-core-install", address); err != nil {
		t.Fatal("seed replay node")
	}
	defer func() { _, _ = pool.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", nodeID) }()

	store := NewStore(pool)
	nodes := fleet.NewNodes(pool)
	requestID := uuid.MustParse("00000000-0000-4000-8000-000000000311")
	operatorID := uuid.MustParse("00000000-0000-4000-8000-000000000321")
	recipe := []byte(`{"revision":9223372036854775000,"window":{"attempt":9223372036854774999}}`)
	issuedAt := time.Now().UTC().Truncate(time.Second)
	in := BinaryCreateInput{RequestID: requestID, NodeID: nodeID, OperatorID: operatorID, Engine: "naive", Arch: "amd64", Address: address, IssuedAt: issuedAt}

	type result struct {
		created BinaryCreateResult
		err     error
	}
	blockerConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire replay concurrency blocker")
	}
	blockerTx, err := blockerConn.Begin(ctx)
	if err != nil {
		blockerConn.Release()
		t.Fatal("begin replay concurrency blocker")
	}
	blockerReleased := false
	defer func() {
		if !blockerReleased {
			_ = blockerTx.Rollback(context.Background())
			blockerConn.Release()
		}
	}()
	var blockerPID int32
	if err := blockerTx.QueryRow(ctx, "SELECT pg_backend_pid()::int4").Scan(&blockerPID); err != nil {
		t.Fatal("read replay blocker PID")
	}
	if _, err := blockerTx.Exec(ctx, "SELECT id FROM nodes WHERE id=$1 FOR UPDATE", nodeID); err != nil {
		t.Fatal("lock replay node before concurrent creates")
	}
	runCtx, runCancel := context.WithTimeout(ctx, 20*time.Second)
	defer runCancel()
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			created, err := store.CreateRecipe(runCtx, nodes, in, recipe)
			results <- result{created: created, err: err}
		}()
	}
	close(start)
	if err := waitCoreInstallCreateWaiters(runCtx, pool, blockerPID); err != nil {
		runCancel()
		_ = blockerTx.Rollback(context.Background())
		blockerConn.Release()
		blockerReleased = true
		for range 2 {
			<-results
		}
		t.Fatal("both concurrent recipe creates did not wait on the same node lock")
	}
	var blockedRows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM node_core_installations WHERE id=$1", requestID).Scan(&blockedRows); err != nil || blockedRows != 0 {
		t.Fatal("concurrent recipe create inserted before the blocker was released")
	}
	if err := blockerTx.Rollback(ctx); err != nil {
		t.Fatal("release replay concurrency blocker")
	}
	blockerConn.Release()
	blockerReleased = true
	var winner, existing BinaryCreateResult
	for range 2 {
		got := <-results
		if got.err != nil {
			t.Fatal("concurrent recipe create failed")
		}
		if got.created.Existing {
			existing = got.created
		} else {
			winner = got.created
		}
	}
	if winner.ID != requestID || winner.Existing || existing.ID != requestID || !existing.Existing || winner.Ticket == "" || existing.Ticket != winner.Ticket {
		t.Fatal("concurrent replay did not produce one new and one existing result")
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM node_core_installations WHERE id=$1", requestID).Scan(&rows); err != nil || rows != 1 {
		t.Fatal("concurrent recipe create produced more than one row")
	}

	before, found, err := store.Get(ctx, nodeID, requestID)
	if err != nil || !found || before.Status != Queued || before.Accepted || before.Intent == nil || before.CreatedAt.IsZero() {
		t.Fatal("read initial core-install record")
	}
	replay, found, err := store.Replay(ctx, in, recipe)
	if err != nil || !found || replay.Status != Queued || replay.ID != before.ID || replay.NodeID != before.NodeID || replay.Engine != before.Engine || string(replay.Intent) != string(before.Intent) || !replay.CreatedAt.Equal(before.CreatedAt) {
		t.Fatal("initial replay changed the persisted record")
	}

	conflict := func(label string, changed BinaryCreateInput, changedRecipe []byte) {
		t.Helper()
		if _, _, err := store.Replay(ctx, changed, changedRecipe); !errors.Is(err, ErrInstallIDConflict) {
			t.Fatalf("%s replay was not rejected as an ID conflict", label)
		}
	}
	changedOperator := in
	changedOperator.OperatorID = uuid.MustParse("00000000-0000-4000-8000-000000000322")
	conflict("operator", changedOperator, recipe)
	changedNode := in
	changedNode.NodeID = uuid.MustParse("00000000-0000-4000-8000-000000000302")
	conflict("node", changedNode, recipe)
	conflict("recipe", in, []byte(`{"revision":9223372036854775001,"window":{"attempt":9223372036854774999}}`))

	busy := in
	busy.RequestID = uuid.MustParse("00000000-0000-4000-8000-000000000312")
	if _, err := store.CreateRecipe(ctx, nodes, busy, recipe); !errors.Is(err, ErrInstallBusy) {
		t.Fatal("new request was not blocked while the node had an active installation")
	}

	accepted, status, version, toolsVersion := true, Succeeded, "1.2.3", "9.8.7"
	if ok, err := store.Apply(ctx, requestID, Queued, false, &Patch{Status: &status, Accepted: &accepted, Version: &version, ToolsVersion: &toolsVersion}); err != nil || !ok {
		t.Fatal("apply terminal core-install state")
	}
	replay, found, err = store.Replay(ctx, in, recipe)
	if err != nil || !found || replay.Status != Succeeded || !replay.Accepted || replay.CurrentVersion == nil || *replay.CurrentVersion != version || replay.CurrentToolsVersion == nil || *replay.CurrentToolsVersion != toolsVersion || replay.UpdatedAt.IsZero() || replay.UpdatedAt.Before(before.UpdatedAt) {
		t.Fatal("replay did not return the current terminal state")
	}
	if replay.ID != before.ID || replay.NodeID != before.NodeID || replay.Engine != before.Engine || string(replay.Intent) != string(before.Intent) || !replay.CreatedAt.Equal(before.CreatedAt) {
		t.Fatal("terminal replay changed immutable record identity")
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM node_core_installations WHERE id=$1", requestID).Scan(&rows); err != nil || rows != 1 {
		t.Fatal("replay duplicated the terminal record")
	}

	if _, err := store.CreateRecipe(ctx, nodes, busy, recipe); err != nil {
		t.Fatal("new request remained busy after the original became terminal")
	}
	if ok, err := store.Apply(ctx, busy.RequestID, Queued, false, &Patch{Status: &status, Accepted: &accepted}); err != nil || !ok {
		t.Fatal("finish the post-terminal replay control")
	}
}

func waitCoreInstallCreateWaiters(ctx context.Context, pool *pgxpool.Pool, blockerPID int32) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var pids []int32
		err := pool.QueryRow(ctx, `WITH RECURSIVE edges AS (
			SELECT a.pid::int4, unnest(pg_blocking_pids(a.pid))::int4 AS blocker
			FROM pg_stat_activity a
			WHERE a.datname=current_database() AND a.pid<>$1 AND a.state='active' AND a.wait_event_type='Lock'
		), reach(pid,ancestor) AS (
			SELECT pid,blocker FROM edges
			UNION
			SELECT reach.pid,edges.blocker FROM reach JOIN edges ON edges.pid=reach.ancestor
		)
		SELECT coalesce(array_agg(DISTINCT pid ORDER BY pid) FILTER (WHERE ancestor=$1),'{}'::int4[])
		FROM reach`, blockerPID).Scan(&pids)
		if err != nil {
			return err
		}
		if len(pids) == 2 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
