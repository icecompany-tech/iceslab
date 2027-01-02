package schema

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestAWGRouteRollbackPostgres(t *testing.T) {
	const name = "iceslab_awg_rollback_test"
	dsn := os.Getenv("ICESLAB_AWG_ROLLBACK_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/"+name || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("unexpected database target")
	}
	if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
		t.Fatal("missing test port")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	var safe bool
	err = db.QueryRowContext(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
    AND to_regnamespace('panel') IS NULL AND to_regclass('public.users') IS NULL`, name).Scan(&safe)
	if err != nil || !safe {
		t.Fatal("expected fresh database")
	}
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA panel"); err != nil {
		t.Fatal(err)
	}
	modules, err := moduleMigrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := providerFor(db, "provisioning", modules["provisioning"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`WITH added AS (
      INSERT INTO panel.native_gre_journal (link_id,revision,plan_sha256,plan,valid_until,status)
      VALUES (gen_random_uuid(),1,repeat('a',64),'{}',now(),'applying') RETURNING link_id)
      INSERT INTO panel.native_gre_awg(link_id,revision,proof) SELECT link_id,1,'{}' FROM added`)
	refused := func() {
		t.Helper()
		_, err := provider.Down(ctx)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("rollback did not enforce withdrawal: %v", err)
		}
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM panel.native_gre_awg").Scan(&count); err != nil || count != 1 {
			t.Fatal("rollback lost binding")
		}
	}
	refused()
	exec("UPDATE panel.native_gre_journal SET status='active',entry_probe='{}',exit_probe='{}'")
	refused()
	exec("UPDATE panel.native_gre_journal SET status='revoking',entry_probe=NULL,exit_probe=NULL,entry_revoked=true")
	refused()
	exec("UPDATE panel.native_gre_journal SET status='revoked',exit_revoked=true")
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT to_regclass('panel.native_gre_awg') IS NULL AND EXISTS(SELECT FROM panel.native_gre_journal WHERE status='revoked')").Scan(&safe); err != nil || !safe {
		t.Fatal("rollback did not preserve terminal journal")
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}
}
