package bindings

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestUpdateBindingPGTransportConflictAndRollback(t *testing.T) {
	dsn := os.Getenv("BINDINGS_CREATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated migrated BINDINGS_CREATE_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated database", err)
	}
	t.Cleanup(db.Close)

	nodeID, profileID, otherProfileID := uuid.New(), uuid.New(), uuid.New()
	bindingID, otherBindingID := uuid.New(), uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1',decode('00','hex'),now())`, nodeID, "binding-update-node-"+nodeID.String()[:8]); err != nil {
		t.Fatal("seed node", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config)
VALUES($1,$2,'xray','{"network":"raw"}'::jsonb),($3,$4,'xray','{"network":"raw"}'::jsonb)`, profileID, "binding-update-profile-"+profileID.String()[:8], otherProfileID, "binding-update-other-"+otherProfileID.String()[:8]); err != nil {
		t.Fatal("seed profiles", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport,overrides)
VALUES($1,$2,$3,25000,'tcp','null'::jsonb),($4,$5,$3,25002,'udp','{"network":"kcp"}'::jsonb)`, bindingID, profileID, nodeID, otherBindingID, otherProfileID); err != nil {
		t.Fatal("seed bindings", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO hosts(binding_id,remark,priority,updated_at) VALUES($1,'Default',0,now()),($2,'Default',0,now())`, bindingID, otherBindingID); err != nil {
		t.Fatal("seed hosts", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM profiles WHERE id IN ($1,$2)`, profileID, otherProfileID)
		_, _ = db.Exec(context.Background(), `DELETE FROM nodes WHERE id=$1`, nodeID)
	})

	deps := &updatePGDeps{allowMove: true}
	writer := NewUpdateWriter(db, deps)
	parsed, err := ParseUpdate([]byte(`{"port":25001,"overrides":{"network":"kcp"}}`))
	if err != nil {
		t.Fatal("parse kcp update", err)
	}
	row, err := writer.Update(ctx, bindingID, parsed)
	if err != nil {
		t.Fatal("switch tcp to udp", err)
	}
	if row.Port != 25001 || row.Transport != "udp" {
		t.Fatalf("switch DTO=%+v", row)
	}
	var port int32
	var transport string
	var overrides []byte
	if err := db.QueryRow(ctx, `SELECT port,transport,overrides FROM profile_node_bindings WHERE id=$1`, bindingID).Scan(&port, &transport, &overrides); err != nil {
		t.Fatal("read switched binding", err)
	}
	if port != 25001 || transport != "udp" || string(overrides) != `{"network": "kcp"}` && string(overrides) != `{"network":"kcp"}` {
		t.Fatalf("stored switch port=%d transport=%s overrides=%s", port, transport, overrides)
	}

	parsed, err = ParseUpdate([]byte(`{"overrides":null}`))
	if err != nil {
		t.Fatal("parse clear overrides", err)
	}
	row, err = writer.Update(ctx, bindingID, parsed)
	if err != nil {
		t.Fatal("clear overrides", err)
	}
	if row.Transport != "tcp" || row.Overrides != nil {
		t.Fatalf("clear DTO=%+v", row)
	}
	if err := db.QueryRow(ctx, `SELECT transport,overrides IS NULL,overrides='null'::jsonb FROM profile_node_bindings WHERE id=$1`, bindingID).Scan(&transport, new(bool), new(bool)); err != nil {
		t.Fatal("read cleared binding", err)
	}
	if transport != "tcp" {
		t.Fatalf("cleared transport=%s", transport)
	}

	parsed, err = ParseUpdate([]byte(`{"port":25002,"overrides":{"network":"kcp"}}`))
	if err != nil {
		t.Fatal("parse conflict update", err)
	}
	if _, err := writer.Update(ctx, bindingID, parsed); err == nil {
		t.Fatal("expected foreign socket conflict")
	} else {
		var conflict *PortConflict
		if !errors.As(err, &conflict) || conflict.Name != "binding-update-other-"+otherProfileID.String()[:8] {
			t.Fatalf("conflict=%T %v", err, err)
		}
	}
	if err := db.QueryRow(ctx, `SELECT port,transport FROM profile_node_bindings WHERE id=$1`, bindingID).Scan(&port, &transport); err != nil {
		t.Fatal("read after conflict", err)
	}
	if port != 25001 || transport != "tcp" {
		t.Fatalf("conflict changed row port=%d transport=%s", port, transport)
	}

	var beforeStamp time.Time
	if err := db.QueryRow(ctx, `SELECT link_changed_at FROM profile_node_bindings WHERE id=$1`, bindingID).Scan(&beforeStamp); err != nil {
		t.Fatal("read before rollback", err)
	}
	deps.failQueue = true
	parsed, err = ParseUpdate([]byte(`{"publicHost":"rollback.example.test"}`))
	if err != nil {
		t.Fatal("parse rollback update", err)
	}
	if _, err := writer.Update(ctx, bindingID, parsed); err == nil {
		t.Fatal("expected sync failure")
	}
	var publicHost *string
	var afterStamp time.Time
	if err := db.QueryRow(ctx, `SELECT public_host,link_changed_at FROM profile_node_bindings WHERE id=$1`, bindingID).Scan(&publicHost, &afterStamp); err != nil {
		t.Fatal("read rollback row", err)
	}
	if publicHost != nil || !afterStamp.Equal(beforeStamp) {
		t.Fatalf("sync rollback left host=%v stamp=%s want nil/%s", publicHost, afterStamp, beforeStamp)
	}
}
