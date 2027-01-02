package schema

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDedicatedCascadesSchemaPostgres(t *testing.T) {
	const database = "iceslab_dedicated_schema_test"
	dsn := os.Getenv("ICESLAB_DEDICATED_SCHEMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 database")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme != "postgres" || parsed.Hostname() != "127.0.0.1" ||
		parsed.Path != "/"+database || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		t.Fatal("expected a dedicated loopback database URL without options")
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("expected an explicit loopback TCP port")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open dedicated cascade schema database")
	}
	defer func() { _ = db.Close() }()
	ctx := t.Context()
	var fresh bool
	if err := db.QueryRowContext(ctx, `SELECT current_database()=$1
 AND inet_server_addr()='127.0.0.1'::inet AND inet_server_port()=$2
 AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
 AND to_regnamespace('panel') IS NULL
 AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database, port).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a non-fresh dedicated cascade database")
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
	if _, err := provider.UpTo(ctx, 17); err != nil {
		t.Fatalf("apply provisioning migrations through 17: %v", err)
	}
	if _, err := provider.UpTo(ctx, 18); err != nil {
		t.Fatalf("18 must be installable before the public catalog exists: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("down 18 before the public catalog: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, false, false); err != nil {
		t.Fatal(err)
	}
	if err := MigratePublic(ctx, dsn, os.DirFS("../../../db/migrations")); err != nil {
		t.Fatalf("migrate public catalog: %v", err)
	}

	leaseNode, entryNode, cascadeID := uuid.New(), uuid.New(), uuid.New()
	seedDedicatedCascadeConflict(t, ctx, db, leaseNode, entryNode, cascadeID)
	if _, err := provider.UpTo(ctx, 18); err == nil || !hasSQLState(err, "55000") {
		t.Fatalf("conflicting dedicated/cascade state did not refuse migration with 55000: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, false, false); err != nil {
		t.Fatal(err)
	}

	if _, err := db.ExecContext(ctx, "DELETE FROM panel.exit_leases WHERE node_id=$1", leaseNode.String()); err != nil {
		t.Fatal("remove migration conflict: ", err)
	}
	if _, err := provider.UpTo(ctx, 18); err != nil {
		t.Fatalf("apply dedicated cascade migration after conflict removal: %v", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_dedicated_cascade_hooks()"); err != nil {
		t.Fatalf("reinstall dedicated cascade hooks: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, true); err != nil {
		t.Fatal(err)
	}

	// A concurrent topology writer must make rollback fail immediately.
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, "UPDATE cascades SET enabled=enabled WHERE id=$1", cascadeID); err != nil {
		t.Fatal(err)
	}
	rollbackCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := provider.Down(rollbackCtx); !hasSQLState(err, "55P03") {
		t.Fatalf("concurrent Down must return lock_not_available: %v", err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, true); err != nil {
		t.Fatal(err)
	}
	liveNode := uuid.New()
	insertDedicatedSchemaLease(t, ctx, db, liveNode)
	if _, err := provider.Down(ctx); err == nil || !hasSQLState(err, "55000") {
		t.Fatalf("Down discarded a live dedicated lease or returned wrong SQLSTATE: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE node_id=$1", liveNode.String()); err != nil {
		t.Fatal("release live schema lease: ", err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("clean Down after releasing dedicated lease: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 18); err != nil {
		t.Fatalf("repeat UpTo18 after clean Down: %v", err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if err := assertDedicatedCascadeObjects(t, ctx, db, true, true); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	assertPreview := func(present bool) {
		t.Helper()
		var installed, native bool
		if err := db.QueryRowContext(ctx, `SELECT to_regprocedure('panel.dedicated_cascade_count(uuid)') IS NOT NULL,
            to_regprocedure('panel.dedicated_native_count(uuid)') IS NOT NULL`).Scan(&installed, &native); err != nil {
			t.Fatal(err)
		}
		if installed != present || native != present {
			t.Fatal("unexpected dedicated preview functions")
		}
		if present {
			var routes, links int64
			if err := db.QueryRowContext(ctx, `SELECT panel.dedicated_cascade_count($1), panel.dedicated_native_count($1)`, uuid.New()).Scan(&routes, &links); err != nil || routes != 0 || links != 0 {
				t.Fatalf("unexpected preview on an unrelated node: %v", err)
			}
		}
	}
	assertPreview(false)
	if _, err := provider.UpTo(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertPreview(true)
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	assertPreview(false)
	if _, err := provider.UpTo(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertPreview(true)

	// An older catalog could have used a different spelling of a UUID.
	// Refuse migration until an operator resolves the conflicting ownership.
	aliasNode := uuid.MustParse("8f091a02-0000-4000-8000-111111111111")
	insertDedicatedSchemaLease(t, ctx, db, aliasNode)
	if _, err := db.ExecContext(ctx, `INSERT INTO panel.shared_exit_pools(pool_id) VALUES('legacy-case')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO panel.shared_exit_candidates
        (pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed)
        VALUES('legacy-case','second',upper($1::text),'9.9.9.9','',1,1,1,true,true)`, aliasNode.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 21); !hasSQLState(err, "55000") {
		t.Fatalf("mixed dedicated/shared ownership was not rejected on upgrade: %v", err)
	}
	var installed bool
	if err := db.QueryRowContext(ctx, "SELECT to_regprocedure('panel.exit_node_key(text)') IS NOT NULL").Scan(&installed); err != nil || installed {
		t.Fatal("failed identity migration left objects")
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM panel.shared_exit_pools WHERE pool_id='legacy-case'"); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 21); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT panel.exit_node_key(upper($1::text))=$1
         AND panel.exit_node_key(replace($1,'-',''))=$1
         AND panel.exit_node_key('LEGACY') <> panel.exit_node_key('legacy')`, aliasNode.String()).Scan(&ok); err != nil || !ok {
		t.Fatal("unexpected normalized node keys")
	}
	// Earlier writers compare raw text. The database itself must fence them.
	if _, err := db.ExecContext(ctx, "INSERT INTO panel.shared_exit_pools(pool_id) VALUES('older-writer')"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO panel.shared_exit_candidates
        (pool_id,candidate_id,node_id,public_ip,group_id,weight,capacity,soft_limit,healthy,confirmed)
        VALUES('older-writer','second',upper($1::text),'8.8.4.4','',1,1,1,true,true)`,
		`INSERT INTO panel.exit_leases
        (id,operation_key,version,state,user_id,pool_id,product,protocol,candidate_id,node_id,public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
        SELECT gen_random_uuid(),'old-private',1,'reserved',user_id,pool_id,product,protocol,candidate_id,upper(node_id),'8.8.4.4',expires_at,ttl_nanos,quarantine_nanos,request_digest,'personal',owner_id,1,1,true,true,'confirmed'
        FROM panel.exit_leases WHERE node_id=$1 AND state='reserved'`,
	} {
		_, err := db.ExecContext(ctx, stmt, aliasNode.String())
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != "23505" || dbErr.ConstraintName != "dedicated_node_exit_conflict" {
			t.Fatalf("legacy writer bypassed dedicated ownership: %v", err)
		}
	}
	if _, err := provider.Down(ctx); !hasSQLState(err, "55000") {
		t.Fatalf("downgrade with a dedicated node: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE node_id=$1", aliasNode.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 21); err != nil {
		t.Fatal(err)
	}
	checkDedicatedClaimMigration(t, ctx, db, provider)
	checkDedicatedBindingMigration(t, ctx, db, provider)
	checkDedicatedBindingRace(t, ctx, db)
	for _, installed := range []bool{true, false, true} {
		if installed {
			if _, err := provider.UpTo(ctx, 24); err != nil {
				t.Fatal(err)
			}
		} else if _, err := provider.Down(ctx); err != nil {
			t.Fatal(err)
		}
		var present, pinned bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass('panel.exit_lease_retirements') IS NOT NULL,
 EXISTS (SELECT FROM pg_trigger
 WHERE tgrelid='panel.exit_leases'::regclass AND tgname='iceslab_dedicated_receipt'
 AND tgenabled IN ('O','A') AND tgfoid=to_regprocedure('panel.guard_dedicated_receipt()'))`).Scan(&pinned, &present); err != nil || present != installed || pinned != installed {
			t.Fatal("dedicated receipt guard migration state")
		}
	}
	for _, installed := range []bool{true, false, true} {
		if installed {
			if _, err := provider.UpTo(ctx, 25); err != nil {
				t.Fatal(err)
			}
		} else if _, err := provider.Down(ctx); err != nil {
			t.Fatal(err)
		}
		var present, pinned bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM pg_index WHERE indexrelid=to_regclass('panel.exit_leases_dedicated_due')
 AND indrelid='panel.exit_leases'::regclass AND indisvalid AND indpred IS NOT NULL),
 to_regclass('panel.exit_lease_retirements') IS NOT NULL`).Scan(&present, &pinned)
		if err != nil || present != installed || !pinned {
			t.Fatal("dedicated expiry index migration state")
		}
	}
}

func assertDedicatedCascadeObjects(t *testing.T, ctx context.Context, db *sql.DB, wantModule, wantHooks bool) error {
	t.Helper()
	var gates, nodeFunction, guardFunction, installerFunction, view bool
	var triggers int
	if err := db.QueryRowContext(ctx, `SELECT
 to_regclass('panel.dedicated_cascade_gates') IS NOT NULL,
 to_regprocedure('panel.dedicated_node_uuid(text)') IS NOT NULL,
 to_regprocedure('panel.guard_dedicated_cascades()') IS NOT NULL,
 to_regprocedure('panel.install_dedicated_cascade_hooks()') IS NOT NULL,
 to_regclass('panel.dedicated_cascade_nodes') IS NOT NULL,
 (SELECT count(*) FROM pg_trigger WHERE tgname='iceslab_dedicated_cascade' AND tgenabled IN ('O','A'))::int`).Scan(
		&gates, &nodeFunction, &guardFunction, &installerFunction, &view, &triggers); err != nil {
		return err
	}
	if gates != wantModule || nodeFunction != wantModule || guardFunction != wantModule || installerFunction != wantModule ||
		view != wantHooks || (wantHooks && triggers != 9) || (!wantHooks && triggers != 0) {
		return errors.New("dedicated cascade migration left an unexpected partial object set")
	}
	return nil
}

func seedDedicatedCascadeConflict(t *testing.T, ctx context.Context, db *sql.DB, leaseNode, entryNode, cascadeID uuid.UUID) {
	t.Helper()
	for _, node := range []uuid.UUID{leaseNode, entryNode} {
		if _, err := db.ExecContext(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,$2,'fixture',now())`, node, node.String()+".test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO panel.exit_leases
(id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
VALUES($1,$2,1,'reserved','schema-user','','schema-pool','schema-product','xray','schema-candidate',$3,'8.8.8.8',now()+interval '1 hour',60000000000,60000000000,'schema-digest','dedicated_node','schema-user',1,1,true,true,'confirmed')`, uuid.New(), "schema-conflict-"+leaseNode.String(), leaseNode.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,true,now())`, cascadeID, "schema-conflict-"+cascadeID.String()); err != nil {
		t.Fatal(err)
	}
	position0, position1 := uuid.New(), uuid.New()
	if _, err := db.ExecContext(ctx, `INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol,link_protocol)
VALUES($1,$3,0,'xray','vless'),($2,$3,1,NULL,'vless')`, position0, position1, cascadeID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2),($3,$4)`, position0, entryNode, position1, leaseNode); err != nil {
		t.Fatal(err)
	}
}

func insertDedicatedSchemaLease(t *testing.T, ctx context.Context, db *sql.DB, node uuid.UUID) {
	t.Helper()
	if _, err := db.ExecContext(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,$2,'fixture',now())`, node, node.String()+".test"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO panel.exit_leases
(id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state)
VALUES($1,$2,1,'reserved','schema-live','','schema-pool','schema-product','xray','schema-candidate',$3,'1.1.1.1',now()+interval '1 hour',60000000000,60000000000,'schema-live-digest','dedicated_node','schema-live',1,1,true,true,'confirmed')`, uuid.New(), "schema-live-"+node.String(), node.String()); err != nil {
		t.Fatal(err)
	}
}
