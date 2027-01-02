package schema

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"
)

func checkDedicatedBindingMigration(t *testing.T, ctx context.Context, db *sql.DB, provider *goose.Provider) {
	t.Helper()
	node, other, profile, binding := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal("prepare dedicated binding migration fixture", err)
		}
	}
	installed := func(want bool) {
		t.Helper()
		var hooks int
		var exists bool
		if err := db.QueryRowContext(ctx, "SELECT count(*),to_regprocedure('panel.install_dedicated_binding_hooks()') IS NOT NULL FROM pg_trigger WHERE tgname='iceslab_dedicated_binding' AND tgenabled IN ('O','A')").Scan(&hooks, &exists); err != nil || exists != want || want && hooks != 2 || !want && hooks != 0 {
			t.Fatal("unexpected dedicated binding hooks")
		}
	}
	insertDedicatedSchemaLease(t, ctx, db, node)
	exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$2,'fixture',now())", other, other.String()+".test")
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'binding-migration','xray','{}')", profile)
	exec("INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport) VALUES($1,$2,$3,35871,'tcp')", binding, node, profile)
	if _, err := provider.UpTo(ctx, 23); !hasSQLState(err, "55000") {
		t.Fatal("upgrade accepted existing ordinary entry or returned wrong SQLSTATE")
	}
	installed(false)
	exec("UPDATE profile_node_bindings SET node_id=$2 WHERE id=$1", binding, other)
	if _, err := provider.UpTo(ctx, 23); err != nil {
		t.Fatal("install dedicated binding hooks", err)
	}
	exec("SELECT panel.install_dedicated_binding_hooks()")
	installed(true)
	_, err := db.ExecContext(ctx, "UPDATE profile_node_bindings SET node_id=$2 WHERE id=$1", binding, node)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "dedicated_node_binding_conflict" {
		t.Fatal("enabled binding moved to a dedicated node")
	}
	if _, err = provider.Down(ctx); !hasSQLState(err, "55000") {
		t.Fatal("unprotected downgrade with a dedicated node")
	}
	installed(true)
	exec("DELETE FROM panel.exit_leases WHERE node_id=$1", node.String())
	exec("UPDATE profile_node_bindings SET node_id=$2 WHERE id=$1", binding, node)
	if _, err = provider.Down(ctx); err != nil {
		t.Fatal("clean downgrade of dedicated binding guard", err)
	}
	installed(false)
	if _, err = provider.UpTo(ctx, 23); err != nil {
		t.Fatal("repeat dedicated binding upgrade", err)
	}
	installed(true)
}
