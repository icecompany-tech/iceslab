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
	root := os.DirFS("../../../../panel-backend/prisma/migrations")
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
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
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(72707369)`).Scan(&locked); err != nil || !locked {
			t.Fatalf("%s lock=%v err=%v", label, locked, err)
		}
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(72707369)`); err != nil {
			t.Fatalf("%s unlock: %v", label, err)
		}
	}
	if err := BootstrapStand(ctx, dsn, root, slog.Default()); err == nil || !strings.Contains(err.Error(), "initialize Go schema") {
		t.Fatalf("unexpected bootstrap error: %v", err)
	}
	checkState("after public failure")
	if _, err := db.ExecContext(ctx, `ALTER TABLE panel.goose_platform RENAME TO goose_platform_probe_old`); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapStand(ctx, dsn, root, slog.Default()); err != nil {
		t.Fatal(err)
	}
	checkState("after resume")
}
