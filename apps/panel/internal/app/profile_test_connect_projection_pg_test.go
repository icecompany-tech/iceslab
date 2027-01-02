package app

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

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
	u, err := url.Parse(dsn)
	if err != nil || !profileConnectDSNAllowed(u) {
		t.Fatal("requires loopback iceslab_profile_connect_test with only sslmode=disable")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var current string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&current); err != nil {
		t.Fatal(err)
	}
	if current != "iceslab_profile_connect_test" {
		t.Fatalf("database=%q", current)
	}
	profileID, nodeID, bindingID, hostID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	name := "profile-connect-" + profileID.String()[:8]
	nodeName := "node-connect-" + nodeID.String()[:8]
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, q := range []struct {
			sql string
			arg any
		}{{`DELETE FROM hosts WHERE id=$1`, hostID}, {`DELETE FROM profile_node_bindings WHERE id=$1`, bindingID}, {`DELETE FROM profiles WHERE id=$1`, profileID}, {`DELETE FROM nodes WHERE id=$1`, nodeID}} {
			if _, err := pool.Exec(cleanupCtx, q.sql, q.arg); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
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

func profileConnectDSNAllowed(u *url.URL) bool {
	return u.Hostname() == "127.0.0.1" && u.Path == "/iceslab_profile_connect_test" && u.Fragment == "" && u.RawQuery == "sslmode=disable" && (u.Scheme == "postgres" || u.Scheme == "postgresql")
}

func TestProfileConnectDSNGuard(t *testing.T) {
	for _, tc := range []struct {
		dsn string
		ok  bool
	}{
		{"postgres://127.0.0.1/iceslab_profile_connect_test?sslmode=disable", true},
		{"postgres://127.0.0.1/iceslab_profile_connect_test?sslmode=disable&sslmode=disable", false},
		{"postgres://127.0.0.1/iceslab_profile_connect_test?sslmode=disable#x", false},
		{"postgres://localhost/iceslab_profile_connect_test?sslmode=disable", false},
	} {
		u, err := url.Parse(tc.dsn)
		if err != nil || profileConnectDSNAllowed(u) != tc.ok {
			t.Fatalf("dsn=%q ok=%v", tc.dsn, tc.ok)
		}
	}
}
