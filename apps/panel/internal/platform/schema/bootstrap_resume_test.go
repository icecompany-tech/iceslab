package schema

import (
	"context"
	"database/sql"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBootstrapStandResumesAfterPublicFailure(t *testing.T) {
	dsn := os.Getenv("PANEL_RESUME_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated loopback iceslab_resume_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_resume_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("requires dedicated loopback iceslab_resume_test without query")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var current string
	if err := db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != "iceslab_resume_test" {
		t.Fatal(current)
	}
	if _, err := db.ExecContext(ctx, `CREATE SCHEMA panel; CREATE TABLE panel.goose_platform (probe boolean)`); err != nil {
		t.Fatal(err)
	}
	root := os.DirFS("../../../db/migrations")
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Fail the receipt after both ALTER TABLE statements, without changing the bundle.
	const target = "20260922020057_node_chain_status"
	files, err := standPublicFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	index := 0
	for index < len(files) && files[index].name != target {
		index++
	}
	if index == 0 || index >= len(files)-1 {
		t.Fatal("missing middle migration")
	}
	if n, err := standHistory(ctx, conn, files); err != nil || n != 0 {
		t.Fatal("expected empty public migration history")
	}
	if _, err := conn.ExecContext(ctx, `ALTER TABLE public._prisma_migrations ADD CONSTRAINT resume_probe CHECK (migration_name <> '20260922020057_node_chain_status')`); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapStand(ctx, dsn, root, slog.Default()); err == nil || !strings.Contains(err.Error(), target+": record history") || !strings.Contains(err.Error(), "resume_probe") {
		t.Fatalf("expected injected receipt failure: %v", err)
	}
	if n, err := standHistory(ctx, conn, files); err != nil || n != index {
		t.Fatalf("committed prefix=%d want %d: %v", n, index, err)
	}
	checkColumns := func(want int) {
		t.Helper()
		var got int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='nodes' AND column_name IN ('chain_status','chain_sent_at')`).Scan(&got); err != nil || got != want {
			t.Fatalf("chain columns=%d want %d: %v", got, want, err)
		}
	}
	checkLock := func(label string) {
		t.Helper()
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(72707369)`).Scan(&locked); err != nil || !locked {
			t.Fatalf("%s lock=%v err=%v", label, locked, err)
		}
		var unlocked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock(72707369)`).Scan(&unlocked); err != nil || !unlocked {
			t.Fatalf("%s unlock=%v err=%v", label, unlocked, err)
		}
	}
	checkLock("after public failure")
	checkColumns(0)
	if _, err := conn.ExecContext(ctx, `ALTER TABLE public._prisma_migrations DROP CONSTRAINT resume_probe`); err != nil {
		t.Fatal(err)
	}

	checkState := func(label string) {
		t.Helper()
		files, err := standPublicFiles(root)
		if err != nil {
			t.Fatalf("%s public files: %v", label, err)
		}
		next, err := standHistory(ctx, conn, files)
		if err != nil || next != len(files) {
			t.Fatalf("%s history next=%d want %d err=%v", label, next, len(files), err)
		}
		checkLock(label)
	}
	if err := BootstrapStand(ctx, dsn, root, slog.Default()); err == nil || !strings.Contains(err.Error(), "initialize Go schema") {
		t.Fatalf("unexpected bootstrap error: %v", err)
	}
	checkColumns(2)
	checkState("after private failure")
	if _, err := db.ExecContext(ctx, `ALTER TABLE panel.goose_platform RENAME TO goose_platform_probe_old`); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapStand(ctx, dsn, root, slog.Default()); err != nil {
		t.Fatal(err)
	}
	checkState("after resume")
}
