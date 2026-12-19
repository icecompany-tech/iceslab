package torrents

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Session A enables disable while session B changes the old policy. The confirmation
// decision and corresponding audit event must refer to the locked, committed policy.
func TestPolicyLocksConfirmationAndAudit(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("missing PANEL_TEST_DATABASE_URL")
		}
		t.Skip("missing PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	base, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	schema := "torrent_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = base.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := base.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	for _, table := range []string{"app_settings", "admin_audit_events", "nodes"} {
		if _, err := base.Exec(ctx, "CREATE TABLE "+schema+"."+table+" (LIKE public."+table+" INCLUDING ALL)"); err != nil {
			t.Fatal(err)
		}
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	config.ConnConfig.RuntimeParams["application_name"] = schema
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx = kernel.WithPrincipal(ctx, kernel.Principal{AdminID: uuid.NewString(), AdminLabel: "test-operator"})
	svc := New(db, nil, kernel.SystemClock{})
	p := defaultPolicy()
	p.Recording = true
	p.Action = "disable"
	mustSave := func(confirm, blocked bool) {
		t.Helper()
		got, err := svc.save(ctx, p, confirm)
		if err != nil || got != blocked {
			t.Fatalf("blocked=%v, error=%v", got, err)
		}
	}
	mustSave(false, true)
	mustSave(true, false)
	if _, err := db.Exec(ctx, "UPDATE app_settings SET updated_at='2025-01-01T00:00:00Z' WHERE key=$1", policyKey); err != nil {
		t.Fatal(err)
	}
	_, version, err := getPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	mustSave(false, false)
	_, repeated, err := getPolicy(ctx, db)
	if err != nil || !version.Equal(repeated) {
		t.Fatal("identical policy advanced the observation window")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `UPDATE app_settings SET value=jsonb_set(value,'{action}','"record"'::jsonb) WHERE key=$1`, policyKey); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		blocked bool
		err     error
	}
	ch := make(chan outcome, 1)
	go func() { b, e := svc.save(ctx, p, false); ch <- outcome{b, e} }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err = base.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type='Lock' AND datname=current_database() AND application_name=$1 AND query LIKE '%app_settings%')`, schema).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case result := <-ch:
			t.Fatalf("unexpectedly finished before release: %+v", result)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("writer did not reach policy lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-ch:
		if result.err != nil || !result.blocked {
			t.Fatalf("stale confirmation: %+v", result)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("policy writer timed out")
	}
	var n int
	var raw []byte
	if err = db.QueryRow(ctx, "SELECT count(*) FROM admin_audit_events").Scan(&n); err != nil || n != 1 {
		t.Fatalf("event count %d, err %v", n, err)
	}
	if err = db.QueryRow(ctx, "SELECT value FROM app_settings WHERE key=$1", policyKey).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var saved Policy
	if err = json.Unmarshal(raw, &saved); err != nil || saved.Action != "record" {
		t.Fatalf("stored action %q", saved.Action)
	}
	if _, err = db.Exec(ctx, "ALTER TABLE admin_audit_events ADD CONSTRAINT deny_test_actor CHECK (target_label <> 'BitTorrent') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	if _, e := svc.save(ctx, p, true); e == nil {
		t.Fatal("audit refusal did not roll back")
	}
	snapshot, _, err := getPolicy(ctx, db)
	if err != nil || snapshot.Action != "record" {
		t.Fatalf("partial commit: %v, %v", snapshot, err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,'coverage fixture','127.0.0.1','fixture',now())", uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.attempts(ctx, attemptsFilter{days: 7, limit: 50}); err == nil {
		t.Fatal("missing coverage source yielded an apparent observation")
	}
}
