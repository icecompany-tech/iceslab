package schema

import (
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGoMigrationRehearsal exercises only the schema boundary. It deliberately
// does not start API workers or River consumers: release rollback of running
// queues is a separate acceptance gate.
func TestGoMigrationRehearsal(t *testing.T) {
	raw := os.Getenv("PANEL_MIGRATION_REHEARSAL_DATABASE_URL")
	if raw == "" {
		t.Skip("requires dedicated loopback iceslab_migration_rehearsal_test")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_migration_rehearsal_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("requires dedicated loopback iceslab_migration_rehearsal_test without query")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	root := os.DirFS("../../../db/migrations")
	files, err := standPublicFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 2 {
		t.Fatal("migration bundle is too short for an upgrade rehearsal")
	}
	baseDB := "iceslab_migration_rehearsal_test"
	upgradeDB := baseDB + "_upgrade"
	restoreDB := baseDB + "_restore"
	adminDSN := databaseDSN(raw, "postgres")
	for _, name := range []string{upgradeDB, restoreDB} {
		dropDatabase(t, ctx, adminDSN, name)
	}
	t.Cleanup(func() {
		dropDatabase(t, context.Background(), adminDSN, restoreDB)
		dropDatabase(t, context.Background(), adminDSN, upgradeDB)
	})

	// Clean installation through the same entry point used by api-stand.
	if err := BootstrapStand(ctx, raw, root, slog.Default()); err != nil {
		t.Fatalf("clean install: %v", err)
	}
	assertHistory(t, ctx, raw, len(files))

	// Build a previous release schema by committing every public migration but
	// the last one, then let the Go migrator perform the upgrade.
	createDatabase(t, ctx, adminDSN, upgradeDB)
	previous := databaseDSN(raw, upgradeDB)
	seedPreviousSchema(t, ctx, previous, files[:len(files)-1])
	if err := BootstrapStand(ctx, previous, root, slog.Default()); err != nil {
		t.Fatalf("upgrade from previous schema: %v", err)
	}
	assertHistory(t, ctx, previous, len(files))
	if err := BootstrapStand(ctx, previous, root, slog.Default()); err != nil {
		t.Fatalf("repeat upgrade: %v", err)
	}
	assertHistory(t, ctx, previous, len(files))

	// A checksum mismatch must fail closed before any migration is applied.
	corruptChecksum(t, ctx, previous, files[0])
	err = BootstrapStand(ctx, previous, root, slog.Default())
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("checksum mismatch was accepted: %v", err)
	}
	repairChecksum(t, ctx, previous, files[0])
	if err := BootstrapStand(ctx, previous, root, slog.Default()); err != nil {
		t.Fatalf("resume after checksum repair: %v", err)
	}
	wantState := seedRehearsalState(t, ctx, previous)
	awgHistory := seedRehearsalAWGHistory(t, ctx, previous)

	// Capture database N before committing the synthetic N+1 tail. The source
	// database must retain that tail after the old health check rejects it.
	probe(t, ctx, previous, "upgrade-probe")
	dump := filepath.Join(t.TempDir(), "migration-rehearsal.dump")
	pgBin := os.Getenv("PANEL_MIGRATION_REHEARSAL_PG_BIN")
	if pgBin == "" {
		pgBin = "pg_dump"
	}
	runTool(t, pgBin, "--dbname="+previous, "--format=custom", "--no-owner", "--no-acl", "--file="+dump)
	if info, err := os.Stat(dump); err != nil || info.Size() == 0 {
		t.Fatalf("verified dump is empty: %v", err)
	}
	assertOldMigratorRejectsCommittedTail(t, ctx, previous, root)
	assertCommittedTailIntact(t, ctx, previous)
	assertRehearsalState(t, ctx, previous, wantState)

	// Restore exactly N into a fresh database. The old verifier must accept it,
	// the probe must survive, and N+1 must not appear in the restored copy.
	createDatabase(t, ctx, adminDSN, restoreDB)
	restored := databaseDSN(raw, restoreDB)
	pgRestore := os.Getenv("PANEL_MIGRATION_REHEARSAL_PG_RESTORE")
	if pgRestore == "" {
		pgRestore = "pg_restore"
	}
	runTool(t, pgRestore, "--dbname="+restored, "--no-owner", "--no-acl", dump)
	assertHistory(t, ctx, restored, len(files))
	assertProbe(t, ctx, restored, "upgrade-probe")
	assertNoTable(t, ctx, restored, "migration_rehearsal_additive")
	assertRehearsalAWGHistory(t, ctx, restored, awgHistory)
	if _, err := VerifyPublic(ctx, restored, root); err != nil {
		t.Fatalf("old verifier rejected restored N: %v", err)
	}
	assertRehearsalState(t, ctx, restored, wantState)
	exerciseRehearsalAWGRotation(t, ctx, restored, awgHistory)
	assertRehearsalAWGHistory(t, ctx, restored, awgHistory)
	if _, err := VerifyPublic(ctx, restored, root); err != nil {
		t.Fatalf("repeat verifier rejected restored N: %v", err)
	}
	assertRehearsalStateStable(t, ctx, restored, wantState)
	assertRehearsalAWGHistory(t, ctx, restored, awgHistory)
}

type rehearsalState struct {
	riverCount int
	riverData  string
	status     string
	revision   int
}

// seedRehearsalState installs one real River row and a small public control
// record. Both are included in the N dump and let the restore check cover
// queue/status data without starting consumers or mutating production code.
func seedRehearsalState(t *testing.T, ctx context.Context, dsn string) rehearsalState {
	t.Helper()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open River rehearsal pool")
	}
	defer pool.Close()
	if err := UpMemberships(ctx, pool, slog.Default()); err != nil {
		t.Fatalf("prepare River schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE public.migration_rehearsal_control (
		id integer PRIMARY KEY, status text NOT NULL, revision integer NOT NULL)`); err != nil {
		t.Fatal("create rehearsal control")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.migration_rehearsal_control(id,status,revision)
		VALUES (1,'ready',7)`); err != nil {
		t.Fatal("seed rehearsal control")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO panel.river_job
		(kind,queue,args,state,max_attempts,finalized_at,scheduled_at)
		VALUES ('migration_rehearsal','rehearsal','{"step":"N","revision":7}'::jsonb,
		'available',3,NULL,now())`); err != nil {
		t.Fatal("seed River rehearsal job")
	}
	return readRehearsalState(t, ctx, dsn)
}

func readRehearsalState(t *testing.T, ctx context.Context, dsn string) rehearsalState {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var state rehearsalState
	if err := db.QueryRowContext(ctx, `SELECT count(*),
		coalesce(string_agg(kind||'|'||queue||'|'||state||'|'||args::text, ',' ORDER BY id),'')
		FROM panel.river_job WHERE kind='migration_rehearsal'`).Scan(&state.riverCount, &state.riverData); err != nil {
		t.Fatalf("read River rehearsal state: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT status,revision FROM public.migration_rehearsal_control WHERE id=1`).Scan(&state.status, &state.revision); err != nil {
		t.Fatalf("read rehearsal control: %v", err)
	}
	return state
}

func assertRehearsalState(t *testing.T, ctx context.Context, dsn string, want rehearsalState) {
	t.Helper()
	got := readRehearsalState(t, ctx, dsn)
	if got != want {
		t.Fatalf("rehearsal state changed: got=%+v want=%+v", got, want)
	}
}

func assertRehearsalStateStable(t *testing.T, ctx context.Context, dsn string, want rehearsalState) {
	t.Helper()
	assertRehearsalState(t, ctx, dsn, want)
	assertRehearsalState(t, ctx, dsn, want)
}

// assertOldMigratorRejectsCommittedTail models an N→N+1 release boundary:
// the additive table and receipt are committed, then the old bundle's health
// check must fail closed instead of silently accepting the newer schema.
func assertOldMigratorRejectsCommittedTail(t *testing.T, ctx context.Context, dsn string, src fs.FS) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE public.migration_rehearsal_additive (id integer PRIMARY KEY, label text NOT NULL)`); err != nil {
		t.Fatal("commit additive migration", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO public._prisma_migrations
		(id,checksum,migration_name,finished_at,started_at,applied_steps_count)
		VALUES(gen_random_uuid()::text,$1,$2,clock_timestamp(),clock_timestamp(),1)`, strings.Repeat("a", 64), "20991231000000_rehearsal_additive"); err != nil {
		t.Fatal("commit additive receipt", err)
	}
	if _, err := VerifyPublic(ctx, dsn, src); err == nil || !strings.Contains(err.Error(), "exceeds the selected migration set") {
		t.Fatalf("old migration health accepted committed tail: %v", err)
	}
}

func assertCommittedTailIntact(t *testing.T, ctx context.Context, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tableExists, receiptExists bool
	if err := db.QueryRowContext(ctx, "SELECT to_regclass('public.migration_rehearsal_additive') IS NOT NULL").Scan(&tableExists); err != nil || !tableExists {
		t.Fatalf("source N+1 table disappeared: %v", err)
	}
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM public._prisma_migrations WHERE migration_name=$1)", "20991231000000_rehearsal_additive").Scan(&receiptExists); err != nil || !receiptExists {
		t.Fatalf("source N+1 receipt disappeared: %v", err)
	}
}

func assertNoTable(t *testing.T, ctx context.Context, dsn, name string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", "public."+name).Scan(&exists); err != nil || exists {
		t.Fatalf("restored N contains N+1 table: %v", err)
	}
}

func databaseDSN(raw, database string) string {
	u, _ := url.Parse(raw)
	u.Path = "/" + database
	return u.String()
}

func createDatabase(t *testing.T, ctx context.Context, adminDSN, name string) {
	t.Helper()
	db, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE DATABASE "`+name+`"`); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
}

func dropDatabase(t *testing.T, ctx context.Context, adminDSN, name string) {
	t.Helper()
	db, err := sql.Open("pgx", adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, _ = db.ExecContext(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`)
}

func seedPreviousSchema(t *testing.T, ctx context.Context, dsn string, files []standMigration) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock(72707369)"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(72707369)") }()
	if _, err := standHistory(ctx, conn, files); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if err := applyStandMigration(ctx, conn, file); err != nil {
			t.Fatalf("seed previous migration %s: %v", file.name, err)
		}
	}
}

func assertHistory(t *testing.T, ctx context.Context, dsn string, want int) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM public._prisma_migrations WHERE finished_at IS NOT NULL AND rolled_back_at IS NULL").Scan(&got); err != nil || got != want {
		t.Fatalf("migration history=%d want %d: %v", got, want, err)
	}
}

func corruptChecksum(t *testing.T, ctx context.Context, dsn string, file standMigration) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "UPDATE public._prisma_migrations SET checksum=$1 WHERE migration_name=$2", strings.Repeat("0", 64), file.name); err != nil {
		t.Fatal(err)
	}
}

func repairChecksum(t *testing.T, ctx context.Context, dsn string, file standMigration) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "UPDATE public._prisma_migrations SET checksum=$1 WHERE migration_name=$2", file.raw, file.name); err != nil {
		t.Fatal(err)
	}
}

func probe(t *testing.T, ctx context.Context, dsn, label string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS public.migration_rehearsal_probe (id integer PRIMARY KEY, label text NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO public.migration_rehearsal_probe(id,label) VALUES(1,$1)", label); err != nil {
		t.Fatal(err)
	}
}

func assertProbe(t *testing.T, ctx context.Context, dsn, want string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got string
	if err := db.QueryRowContext(ctx, "SELECT label FROM public.migration_rehearsal_probe WHERE id=1").Scan(&got); err != nil || got != want {
		t.Fatalf("restored probe=%q want %q: %v", got, want, err)
	}
}

func runTool(t *testing.T, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s failed: %v (%s)", filepath.Base(name), err, strings.TrimSpace(string(out)))
	}
}
