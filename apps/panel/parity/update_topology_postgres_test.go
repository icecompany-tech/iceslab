package parity_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type topologyUpdateEffects struct {
	queue  *membership.Queue
	calls  int
	failAt int
}

func (e *topologyUpdateEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	e.calls++
	if err := e.queue.EnqueueInboundSync(ctx, tx, id); err != nil {
		return err
	}
	if e.failAt > 0 && e.calls == e.failAt {
		return errors.New("fixture topology update enqueue failure")
	}
	return nil
}

func topologyUpdateFixtureAllowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") && u.Port() != "" && u.Path == "/iceslab_cascade_http_test" && (u.RawQuery == "" || u.RawQuery == "sslmode=disable") && u.Fragment == ""
}

func cascadeTopologyDigest(ctx context.Context, db *pgxpool.Pool, id uuid.UUID) (string, error) {
	const query = `
SELECT md5(jsonb_build_object(
  'cascade', (SELECT to_jsonb(c) FROM cascades c WHERE c.id=$1),
  'hops', COALESCE((SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM cascade_hops h WHERE h.cascade_id=$1), '[]'::jsonb),
  'positions', COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM cascade_positions p WHERE p.cascade_id=$1), '[]'::jsonb),
  'positionNodes', COALESCE((SELECT jsonb_agg(to_jsonb(n) ORDER BY n.position_id,n.node_id) FROM cascade_position_nodes n JOIN cascade_positions p ON p.id=n.position_id WHERE p.cascade_id=$1), '[]'::jsonb),
  'directions', COALESCE((SELECT jsonb_agg(to_jsonb(d) ORDER BY d.id) FROM cascade_directions d WHERE d.cascade_id=$1), '[]'::jsonb),
  'directionNodes', COALESCE((SELECT jsonb_agg(to_jsonb(n) ORDER BY n.direction_id,n.node_id) FROM cascade_direction_nodes n JOIN cascade_directions d ON d.id=n.direction_id WHERE d.cascade_id=$1), '[]'::jsonb),
  'links', COALESCE((SELECT jsonb_agg(to_jsonb(l) ORDER BY l.id) FROM cascade_links l WHERE l.cascade_id=$1), '[]'::jsonb),
  'tunnels', COALESCE((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM cascade_tunnels t WHERE t.cascade_id=$1), '[]'::jsonb)
)::text)`
	var digest string
	if err := db.QueryRow(ctx, query, id).Scan(&digest); err != nil {
		return "", err
	}
	return digest, nil
}

func TestCascadeTopologyUpdateFixtureRollsBackAndSyncsRemovedNode(t *testing.T) {
	dsn := os.Getenv("PANEL_CASCADE_HTTP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_CASCADE_HTTP_TEST_DATABASE_URL to an isolated migrated PostgreSQL database")
	}
	if !topologyUpdateFixtureAllowed(dsn) {
		t.Fatal("requires dedicated loopback iceslab_cascade_http_test")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open test database")
	}
	defer db.Close()
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_cascade_http_test' AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades)`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected empty migrated cascade fixture")
	}
	if err := membership.Migrate(ctx, db, nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := membership.NewQueue(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	effects := &topologyUpdateEffects{queue: jobs}
	writer := cascades.NewWriter(db, cascades.WriterDependencies{Effects: effects})
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	name := "topology-update-" + uuid.NewString()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=ANY($1::text[])", []any{[]string{a.String(), b.String(), c.String()}}},
			{"DELETE FROM cascades WHERE name=$1", []any{name}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b, c}}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("fixture cleanup failed: %v", err)
			}
		}
		var empty bool
		if err := db.QueryRow(clean, `SELECT NOT EXISTS(SELECT FROM cascades WHERE name=$1) AND NOT EXISTS(SELECT FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=ANY($2::text[]))`, name, []string{a.String(), b.String(), c.String()}).Scan(&empty); err != nil || !empty {
			t.Errorf("fixture cleanup residue check failed")
		}
	}()
	for _, id := range []uuid.UUID{a, b, c} {
		if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$2,'fixture',now())", id, id.String()+".test"); err != nil {
			t.Fatal(err)
		}
	}
	entry, link := "xray", "vless"
	old := input.Create{Name: name, Mode: "chain", Hops: []input.Hop{
		{NodeID: a, Position: 0, EntryProtocol: &entry, LinkProtocol: &link},
		{NodeID: c, Position: 1},
	}}
	id, err := writer.Create(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	beforeDigest, err := cascadeTopologyDigest(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	var beforeRev = make(map[uuid.UUID]int64)
	var beforeJobs = make(map[uuid.UUID]int)
	for _, node := range []uuid.UUID{a, b, c} {
		var rev int64
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", node).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		beforeRev[node] = rev
		var jobsCount int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String()).Scan(&jobsCount); err != nil {
			t.Fatal(err)
		}
		beforeJobs[node] = jobsCount
	}
	effects.calls, effects.failAt = 0, 2
	updated := input.Update{Create: input.Create{Hops: []input.Hop{
		{NodeID: b, Position: 0, EntryProtocol: &entry, LinkProtocol: &link},
		{NodeID: c, Position: 1},
	}}, HopsSet: true}
	if err := writer.UpdateFields(ctx, id, updated); err == nil || effects.calls != 2 {
		t.Fatal("expected second enqueue failure")
	}
	afterFailedDigest, err := cascadeTopologyDigest(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	if afterFailedDigest != beforeDigest {
		t.Fatal("failed update changed cascade metadata or topology/material rows")
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2", id, a).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed update lost old topology: count=%d err=%v", count, err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2", id, b).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed update left new topology: count=%d err=%v", count, err)
	}
	for _, node := range []uuid.UUID{a, b, c} {
		var rev int64
		var jobsNow int
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", node).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String()).Scan(&jobsNow); err != nil {
			t.Fatal(err)
		}
		if rev != beforeRev[node] || jobsNow != beforeJobs[node] {
			t.Fatalf("failed update changed node %s: revision %d/%d jobs %d/%d", node, rev, beforeRev[node], jobsNow, beforeJobs[node])
		}
	}

	effects.calls, effects.failAt = 0, 0
	if err := writer.UpdateFields(ctx, id, updated); err != nil {
		t.Fatal(err)
	}
	afterSuccessDigest, err := cascadeTopologyDigest(ctx, db, id)
	if err != nil {
		t.Fatal(err)
	}
	if afterSuccessDigest == beforeDigest {
		t.Fatal("successful update did not change the topology projection")
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2", id, a).Scan(&count); err != nil || count != 0 {
		t.Fatalf("successful update retained removed node: count=%d err=%v", count, err)
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2", id, b).Scan(&count); err != nil || count != 1 {
		t.Fatalf("successful update omitted new node: count=%d err=%v", count, err)
	}
	for _, node := range []uuid.UUID{a, b, c} {
		var rev int64
		var jobsNow int
		if err := db.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", node).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1", node.String()).Scan(&jobsNow); err != nil {
			t.Fatal(err)
		}
		wantRev, wantJobs := beforeRev[node], beforeJobs[node]
		if node == a || node == b || node == c {
			wantRev++
			wantJobs++
		}
		if rev != wantRev || jobsNow != wantJobs {
			t.Fatalf("successful update did not sync participant %s: revision %d/%d jobs %d/%d", node, rev, wantRev, jobsNow, wantJobs)
		}
	}
}
