package app

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This is opt-in because it needs a separately migrated PostgreSQL database.
// It proves the production Catalog/Fleet readers are wired to the projection;
// the unit tests above cover the same fallback matrix without a database.
func TestProfileConnectProjectionPG(t *testing.T) {
	dsn := os.Getenv("PANEL_PROFILE_CONNECT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_PROFILE_CONNECT_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	profileID, nodeID, bindingID, hostID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	name := "profile-connect-" + profileID.String()[:8]
	nodeName := "node-connect-" + nodeID.String()[:8]
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM hosts WHERE id=$1`, hostID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM profile_node_bindings WHERE id=$1`, bindingID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM profiles WHERE id=$1`, profileID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM nodes WHERE id=$1`, nodeID)
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,'198.51.100.10','online',decode('00','hex'),now())`, []any{nodeID, nodeName}},
		{`INSERT INTO profiles(id,name,protocol,config,enabled) VALUES($1,$2,'xray','{"realityServerNames":["sni.pg.example"]}',true)`, []any{profileID, name}},
		{`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,public_host,public_port,transport,enabled) VALUES($1,$2,$3,443,'front.pg.example',9443,'tcp',true)`, []any{bindingID, profileID, nodeID}},
		{`INSERT INTO hosts(id,binding_id,remark,priority,enabled,address_override,port_override,updated_at) VALUES($1,$2,'front',0,true,NULL,8443,now())`, []any{hostID, bindingID}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	got, err := newProfileConnectProjection(pool).Projection(ctx, profileID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Targets) != 1 {
		t.Fatalf("targets=%d want 1", len(got.Targets))
	}
	target := got.Targets[0]
	if target.BindingID != bindingID || target.HostID == nil || *target.HostID != hostID || target.NodeName != nodeName || target.Endpoint != "front.pg.example" || target.Port != 8443 || target.SNI == nil || *target.SNI != "sni.pg.example" {
		t.Fatalf("target=%#v", target)
	}
}
