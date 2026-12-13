package profilecreate

import (
	"context"
	"errors"
	"os"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type deleteTestEffects struct {
	nodes []uuid.UUID
	fail  bool
}

func (e *deleteTestEffects) EnqueueInboundSync(_ context.Context, _ pgx.Tx, node uuid.UUID) error {
	if e.fail {
		return errors.New("synthetic queue failure")
	}
	e.nodes = append(e.nodes, node)
	return nil
}

func TestDeleteProfileSchedulesAffectedNodes(t *testing.T) {
	dsn := os.Getenv("PROFILE_CREATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated migrated PROFILE_CREATE_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	profileID, nodeA, nodeB := uuid.New(), uuid.New(), uuid.New()
	name := "pd-" + profileID.String()
	for _, node := range []uuid.UUID{nodeA, nodeB} {
		if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,($2::varchar || '.invalid'),decode('00','hex'),now())`, node, "pd-node-"+node.String()[:8]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM nodes WHERE id = ANY($1::uuid[])`, []uuid.UUID{nodeA, nodeB})
	})
	if _, err := pool.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')`, profileID, name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp'),($4,$2,$5,8443,'tcp')`, uuid.New(), profileID, nodeA, uuid.New(), nodeB); err != nil {
		t.Fatal(err)
	}
	effects := &deleteTestEffects{}
	if err := NewDeleteWriter(pool, effects).Delete(ctx, profileID); err != nil {
		t.Fatal(err)
	}
	sort.Slice(effects.nodes, func(i, j int) bool { return effects.nodes[i].String() < effects.nodes[j].String() })
	want := []uuid.UUID{nodeA, nodeB}
	sort.Slice(want, func(i, j int) bool { return want[i].String() < want[j].String() })
	if len(effects.nodes) != 2 || effects.nodes[0] != want[0] || effects.nodes[1] != want[1] {
		t.Fatalf("scheduled nodes=%v want=%v", effects.nodes, want)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM profiles WHERE id=$1`, profileID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("profile count=%d err=%v", count, err)
	}

	rollbackID := uuid.New()
	rollbackName := "pd-rollback-" + rollbackID.String()
	if _, err := pool.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')`, rollbackID, rollbackName); err != nil {
		t.Fatal(err)
	}
	rollbackBindingID := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,9001,'tcp')`, rollbackBindingID, rollbackID, nodeA); err != nil {
		t.Fatal(err)
	}
	rollbackEffects := &deleteTestEffects{fail: true}
	if err := NewDeleteWriter(pool, rollbackEffects).Delete(ctx, rollbackID); err == nil {
		t.Fatal("expected queue failure")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM profiles WHERE id=$1`, rollbackID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("rollback profile count=%d err=%v", count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM profile_node_bindings WHERE id=$1`, rollbackBindingID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("rollback binding count=%d err=%v", count, err)
	}
	_, _ = pool.Exec(ctx, `DELETE FROM profiles WHERE id=$1`, rollbackID)
}
