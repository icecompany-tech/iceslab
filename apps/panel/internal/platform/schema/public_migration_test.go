package schema

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPublicReceiptValidation(t *testing.T) {
	files := []standMigration{
		{name: "first", raw: "raw", lf: "lf", crlf: "crlf"},
		{name: "second", raw: "other"},
	}
	cases := []struct {
		label, name, checksum, want string
		index                       int
		finished                    bool
	}{
		{label: "raw", name: "first", checksum: "raw", finished: true},
		{label: "LF", name: "first", checksum: "lf", finished: true},
		{label: "CRLF", name: "first", checksum: "crlf", finished: true},
		{label: "checksum", name: "first", checksum: "other", finished: true, want: "checksum mismatch"},
		{label: "unresolved", name: "first", checksum: "raw", want: "unresolved receipt"},
		{label: "gap", name: "second", checksum: "other", finished: true, want: "canonical prefix"},
		{label: "duplicate", index: 1, name: "first", checksum: "raw", finished: true, want: "canonical prefix"},
		{label: "unexpected tail", index: 2, name: "third", checksum: "any", finished: true, want: "exceeds the selected migration set"},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			err := checkPublicReceipt(files, tc.index, tc.name, tc.checksum, tc.finished)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("wanted %q, got %v", tc.want, err)
			}
		})
	}
}

func TestPublicMigrationLifecycle(t *testing.T) {
	for _, env := range []string{"PANEL_PUBLIC_CLEAN_TEST_DATABASE_URL", "PANEL_PUBLIC_UPGRADE_TEST_DATABASE_URL"} {
		t.Run(env, func(t *testing.T) {
			const clean = "iceslab_public_clean_test"
			const upgrade = "iceslab_public_upgrade_test"
			name := clean
			if env == "PANEL_PUBLIC_UPGRADE_TEST_DATABASE_URL" {
				name = upgrade
			}
			dsn, db := openPublicMigrationFixture(t, env, name)
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			src := os.DirFS("../../../db/migrations")
			files, err := standPublicFiles(src)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := VerifyPublic(ctx, dsn, src); n != 0 || err == nil || !strings.Contains(err.Error(), "pending") {
				t.Fatalf("verify blank database: count=%d, err=%v", n, err)
			}
			var historyExists bool
			if err := db.QueryRowContext(ctx, "SELECT to_regclass('public._prisma_migrations') IS NOT NULL").Scan(&historyExists); err != nil || historyExists {
				t.Fatal("verification wrote history on a blank database")
			}
			if _, err := db.ExecContext(ctx, "CREATE TABLE public.fixture_drift (id integer)"); err != nil {
				t.Fatal("create schema drift fixture")
			}
			if _, err := VerifyPublic(ctx, dsn, src); err == nil || !strings.Contains(err.Error(), "populated without") {
				t.Fatalf("verify accepted public objects without history: %v", err)
			}
			if err := MigratePublic(ctx, dsn, src); err == nil || !strings.Contains(err.Error(), "populated without") {
				t.Fatalf("migrate accepted public objects without history: %v", err)
			}
			if _, err := db.ExecContext(ctx, "DROP TABLE public.fixture_drift"); err != nil {
				t.Fatal("remove schema drift fixture")
			}
			if name == upgrade {
				seedPrismaPublicPrefix(t, ctx, db, files)
				if n, err := VerifyPublic(ctx, dsn, src); n != len(files)-1 || err == nil || !strings.Contains(err.Error(), "pending") {
					t.Fatalf("verify upgrade prefix: count=%d, err=%v", n, err)
				}
			}
			if err := MigratePublic(ctx, dsn, src); err != nil {
				t.Fatal(err)
			}
			var privateExists bool
			if err := db.QueryRowContext(ctx, "SELECT to_regnamespace('panel') IS NOT NULL OR to_regnamespace('panel_scheduler') IS NOT NULL").Scan(&privateExists); err != nil || privateExists {
				t.Fatal("public migration initialized a private schema")
			}
			before := publicFixtureHistory(t, ctx, db)
			if n, err := VerifyPublic(ctx, dsn, src); n != len(files) || err != nil {
				t.Fatalf("verify migrated database: count=%d, err=%v", n, err)
			}
			if err := MigratePublic(ctx, dsn, src); err != nil {
				t.Fatal(err)
			}
			if publicFixtureHistory(t, ctx, db) != before {
				t.Fatal("verification or replay changed migration receipts")
			}
			assertOlderPublicHistoryRejectsTail(t, ctx, db, files)
			first := files[0]
			var checksum string
			if err := db.QueryRowContext(ctx, "SELECT checksum FROM public._prisma_migrations WHERE migration_name=$1", first.name).Scan(&checksum); err != nil {
				t.Fatal("read receipt for restoration")
			}
			defer func() {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				if _, err := db.ExecContext(cleanup, "UPDATE public._prisma_migrations SET checksum=$1 WHERE migration_name=$2", checksum, first.name); err != nil {
					t.Error("restore changed fixture receipt")
				}
			}()
			if _, err := db.ExecContext(ctx, "UPDATE public._prisma_migrations SET checksum='fixture-drift' WHERE migration_name=$1", first.name); err != nil {
				t.Fatal("inject history checksum drift")
			}
			drifted := publicFixtureHistory(t, ctx, db)
			if _, err := VerifyPublic(ctx, dsn, src); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatalf("verify accepted checksum drift: %v", err)
			}
			if err := MigratePublic(ctx, dsn, src); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
				t.Fatalf("migrate accepted checksum drift: %v", err)
			}
			if publicFixtureHistory(t, ctx, db) != drifted {
				t.Fatal("migration changed history after detecting drift")
			}
		})
	}
}

func openPublicMigrationFixture(t *testing.T, env, name string) (string, *sql.DB) {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("requires a dedicated empty loopback database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/"+name ||
		u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires a dedicated loopback database with only sslmode=disable")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open isolated public migration database")
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var allowed bool
	err = db.QueryRowContext(ctx, `SELECT current_database()=$1
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace
			AND relkind IN ('r','p','v','m','S','f','c'))
		AND to_regnamespace('panel') IS NULL AND to_regnamespace('panel_scheduler') IS NULL`, name).Scan(&allowed)
	if err != nil || !allowed {
		t.Fatal("expected the named empty public migration fixture")
	}
	return dsn, db
}

func seedPrismaPublicPrefix(t *testing.T, ctx context.Context, db *sql.DB, files []standMigration) {
	t.Helper()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal("connect migration fixture")
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SET search_path TO public"); err != nil {
		t.Fatal("select public fixture schema")
	}
	if _, err := standHistory(ctx, conn, files); err != nil {
		t.Fatal(err)
	}
	// Execute DDL in order. The first receipt is intentionally recorded late,
	// with zero applied steps, as can happen after a manual resolve --applied.
	for _, file := range files[:len(files)-1] {
		if _, err := conn.ExecContext(ctx, file.sql); err != nil {
			t.Fatalf("seed SQL %s: %v", file.name, err)
		}
		if file.name == files[0].name {
			continue
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO public._prisma_migrations
			(id,checksum,migration_name,finished_at,applied_steps_count)
			VALUES(gen_random_uuid()::text,$1,$2,clock_timestamp(),1)`, file.crlf, file.name); err != nil {
			t.Fatal("seed Prisma receipt")
		}
	}
	first := files[0]
	if _, err := conn.ExecContext(ctx, `INSERT INTO public._prisma_migrations
		(id,checksum,migration_name,started_at,finished_at)
		VALUES(gen_random_uuid()::text,$1,$2,clock_timestamp(),clock_timestamp())`, first.crlf, first.name); err != nil {
		t.Fatal("seed late resolved Prisma receipt")
	}
	last := files[len(files)-1]
	if _, err := conn.ExecContext(ctx, `INSERT INTO public._prisma_migrations
		(id,checksum,migration_name,rolled_back_at)
		VALUES(gen_random_uuid()::text,$1,$2,clock_timestamp())`, last.raw, last.name); err != nil {
		t.Fatal("seed rolled-back Prisma receipt")
	}
}

func assertOlderPublicHistoryRejectsTail(t *testing.T, ctx context.Context, db *sql.DB, files []standMigration) {
	t.Helper()
	if _, _, err := readPublicHistory(ctx, db, files[:len(files)-1]); err == nil || !strings.Contains(err.Error(), "exceeds the selected migration set") {
		t.Fatalf("older bundle accepted active receipt %s: %v", files[len(files)-1].name, err)
	}
}

func publicFixtureHistory(t *testing.T, ctx context.Context, db *sql.DB) string {
	t.Helper()
	var digest string
	err := db.QueryRowContext(ctx, `SELECT md5(string_agg(to_jsonb(m)::text, '' ORDER BY id))
		FROM public._prisma_migrations m`).Scan(&digest)
	if err != nil || digest == "" {
		t.Fatal("snapshot public test migration receipts")
	}
	return digest
}
