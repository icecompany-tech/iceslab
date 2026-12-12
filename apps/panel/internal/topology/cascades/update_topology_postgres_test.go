package cascades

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
	writer := NewWriter(db, WriterDependencies{Effects: effects})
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
