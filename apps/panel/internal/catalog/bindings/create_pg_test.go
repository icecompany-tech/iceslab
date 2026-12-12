package bindings

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
)

type createPGDeps struct {
	failQueue bool
	queued    []uuid.UUID
}

func (d *createPGDeps) NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error) {
	return "binding-pg-node", true, nil
}

func (*createPGDeps) CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, hostcreate.CoreProfile, int32, string) error {
	return nil
}

func (d *createPGDeps) EnqueueInboundSync(_ context.Context, _ pgx.Tx, nodeID uuid.UUID) error {
	if d.failQueue {
		return errors.New("synthetic queue failure")
	}
	d.queued = append(d.queued, nodeID)
	return nil
}

func TestCreateBindingPGWritesDefaultHostAndRollsBack(t *testing.T) {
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

	nodeID, profileID := uuid.New(), uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1',decode('00','hex'),now())`, nodeID, "binding-node-"+nodeID.String()[:8]); err != nil {
		t.Fatal("seed node", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config)
VALUES($1,$2,'xray','{}'::jsonb)`, profileID, "binding-profile-"+profileID.String()[:8]); err != nil {
		t.Fatal("seed profile", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM profiles WHERE id=$1`, profileID)
		_, _ = db.Exec(context.Background(), `DELETE FROM nodes WHERE id=$1`, nodeID)
	})

	deps := &createPGDeps{}
	row, err := NewCreateWriter(db, deps).Create(ctx, CreateInput{ProfileID: profileID, NodeID: nodeID, Port: 24443, Enabled: true})
	if err != nil {
		t.Fatal("create binding", err)
	}
	if row.ID == uuid.Nil || row.ProfileID != profileID || row.NodeID != nodeID || row.Port != 24443 || row.Transport != "tcp" {
		t.Fatalf("unexpected binding row: %+v", row)
	}
	if len(deps.queued) != 1 || deps.queued[0] != nodeID {
		t.Fatalf("queued=%v want one sync for %s", deps.queued, nodeID)
	}
	var bindingCount, hostCount int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM profile_node_bindings WHERE id=$1`, row.ID).Scan(&bindingCount); err != nil {
		t.Fatal("count binding", err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM hosts WHERE binding_id=$1`, row.ID).Scan(&hostCount); err != nil {
		t.Fatal("count default host", err)
	}
	if bindingCount != 1 || hostCount != 1 {
		t.Fatalf("bindingCount=%d hostCount=%d want 1/1", bindingCount, hostCount)
	}

	rollbackProfile, rollbackNode := uuid.New(), uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,'127.0.0.1',decode('00','hex'),now())`, rollbackNode, "binding-rollback-node-"+rollbackNode.String()[:8]); err != nil {
		t.Fatal("seed rollback node", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config)
VALUES($1,$2,'xray','{}'::jsonb)`, rollbackProfile, "binding-rollback-profile-"+rollbackProfile.String()[:8]); err != nil {
		t.Fatal("seed rollback profile", err)
	}
	rollbackDeps := &createPGDeps{failQueue: true}
	if _, err := NewCreateWriter(db, rollbackDeps).Create(ctx, CreateInput{ProfileID: rollbackProfile, NodeID: rollbackNode, Port: 24444, Enabled: true}); err == nil {
		t.Fatal("expected queue failure")
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1`, rollbackProfile).Scan(&bindingCount); err != nil {
		t.Fatal("count rollback binding", err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1`, rollbackProfile).Scan(&hostCount); err != nil {
		t.Fatal("count rollback host", err)
	}
	if bindingCount != 0 || hostCount != 0 {
		t.Fatalf("queue failure left bindingCount=%d hostCount=%d", bindingCount, hostCount)
	}
	_, _ = db.Exec(ctx, `DELETE FROM profiles WHERE id=$1`, rollbackProfile)
	_, _ = db.Exec(ctx, `DELETE FROM nodes WHERE id=$1`, rollbackNode)
}
