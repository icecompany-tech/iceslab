package parity_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
)

func TestCascadeInboundRequestRendersSyntheticComposition(t *testing.T) {
	dsn := os.Getenv("MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !membershipJobsLoopback(cfg.ConnConfig.Host) || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated loopback PostgreSQL fixture")
	}
	const application = "iceslab-inbound-sync-fixture"
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open render fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire render fixture guard")
	}
	defer guard.Release()
	var empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&empty); err != nil || !empty {
		t.Fatal("could not reserve render fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()
	if err := guard.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes)
		AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM keygen_ca)
		AND NOT EXISTS(SELECT FROM panel.river_job)
		AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database()
		  AND backend_type='client backend' AND application_name IS DISTINCT FROM $1)`, application).Scan(&empty); err != nil || !empty {
		t.Fatal("render fixture is not empty")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("render fixture SQL: %v", err)
		}
	}
	a, b := uuid.New(), uuid.New()
	profileA, profileB, bindingA, bindingB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cascade, pos, dir := uuid.New(), uuid.New(), uuid.New()
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,chain_secret,updated_at) VALUES($1,'render-a','127.0.0.1:31001','online','fixture','chain-fixture',now()),($2,'render-b','127.0.0.1:31002','online','fixture','chain-fixture',now())", a, b)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'render-a-profile','xray','{}'),($2,'render-b-profile','xray','{}')", profileA, profileB)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,1443,'tcp'),($4,$5,$6,1444,'tcp')", bindingA, profileA, a, bindingB, profileB, b)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES(gen_random_uuid(),$1,now()),(gen_random_uuid(),$2,now())", bindingA, bindingB)
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'render-cascade',true,now())", cascade)
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", pos, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, a)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)", dir, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", dir, b)
	exec(`INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port)
VALUES(gen_random_uuid(),$1,$2,$3,1,'shadowsocks','{"protocol":"shadowsocks","port":24000,"psk":"fixture","method":"aes-128-gcm"}',24000)`, cascade, a, b)
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM cascades WHERE id=$1", []any{cascade}},
			{"DELETE FROM profiles WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{profileA, profileB}}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b}}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("render fixture cleanup failed")
			}
		}
		var residue bool
		if err := db.QueryRow(clean, `SELECT EXISTS(SELECT FROM users) OR EXISTS(SELECT FROM nodes)
			OR EXISTS(SELECT FROM cascades) OR EXISTS(SELECT FROM keygen_ca)
			OR EXISTS(SELECT FROM panel.river_job)`).Scan(&residue); err != nil || residue {
			t.Errorf("render fixture residue check failed")
		}
	}()
	for _, item := range []struct {
		node uuid.UUID
		role string
	}{{a, "entry"}, {b, "exit"}} {
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			request, err := provision.InboundRequest(ctx, tx, item.node, time.Now().UTC())
			if err != nil {
				return err
			}
			if request == nil {
				return fmt.Errorf("nil inbound request")
			}
			body, err := json.Marshal(request)
			if err != nil {
				return err
			}
			if err := assertCascadeApplyBody(body, 24000, item.role); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatalf("node %s InboundRequest failed: %v", item.node, err)
		}
	}
}
