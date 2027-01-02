package hostcreate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TestLastHostConcurrentCleanup checks the boundary where two callers remove
// the two selected hosts of one squad at the same time. Exactly one may remove
// a non-last selection; the other must observe the committed state and refuse
// the last selected host without opening the unselected fallback host.
func TestLastHostConcurrentCleanup(t *testing.T) {
	f := setup(t)
	g := setup(t)
	profile := f.profile(t, "xray", nil, nil, `{}`)
	hostA, err := f.create(t, profile, 24453, nil)
	if err != nil {
		t.Fatal("create host A", err)
	}
	hostB, err := g.create(t, profile, 24454, nil)
	if err != nil {
		t.Fatal("create host B", err)
	}
	hostV, err := f.create(t, profile, 24455, nil)
	if err != nil {
		t.Fatal("create closed host V", err)
	}

	squad := uuid.New()
	name := f.pref + "-u2-concurrent"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, query := range []string{
			"DELETE FROM group_hosts WHERE group_id=$1",
			"DELETE FROM group_profiles WHERE group_id=$1",
			"DELETE FROM groups WHERE id=$1",
		} {
			if _, err := f.db.Exec(ctx, query, squad); err != nil {
				t.Error("clean concurrent U2 squad fixture", err)
			}
		}
	})
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", squad, name)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)
	exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2),($1,$3)", squad, hostA.ID, hostB.ID)

	var beforeHosts, beforeBindings, beforeJobs, beforeFRevision, beforeGRevision int
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM panel.river_job),
		  (SELECT desired_revision FROM nodes WHERE id=$2),
		  (SELECT desired_revision FROM nodes WHERE id=$3)`, profile, f.node, g.node).
		Scan(&beforeHosts, &beforeBindings, &beforeJobs, &beforeFRevision, &beforeGRevision); err != nil {
		t.Fatal("read concurrent U2 baseline", err)
	}
	if beforeHosts != 3 || beforeBindings != 3 {
		t.Fatalf("fixture must have three hosts on three bindings: hosts=%d bindings=%d", beforeHosts, beforeBindings)
	}

	type result struct {
		id  uuid.UUID
		err error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	start := make(chan struct{})
	results := make(chan result, 2)
	workers := []struct {
		id     uuid.UUID
		writer *Writer
	}{
		{hostA.ID, NewWriter(f.db, f)},
		{hostB.ID, NewWriter(g.db, g)},
	}
	for _, worker := range workers {
		go func(id uuid.UUID, writer *Writer) {
			<-start
			results <- result{id: id, err: writer.Delete(ctx, id, id.String())}
		}(worker.id, worker.writer)
	}

	groupTx, err := f.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin squad lock holder")
	}
	defer func() { _ = groupTx.Rollback(context.Background()) }()
	var groupPID int
	if err := groupTx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&groupPID); err != nil {
		t.Fatal("read squad lock-holder backend pid")
	}
	var lockedSquad uuid.UUID
	if err := groupTx.QueryRow(ctx, "SELECT id FROM groups WHERE id=$1 FOR UPDATE", squad).Scan(&lockedSquad); err != nil {
		t.Fatal("lock squad row")
	}
	if lockedSquad != squad {
		t.Fatal("squad lock holder selected the wrong row")
	}
	close(start)

	blockedDeadline := time.NewTimer(5 * time.Second)
	defer blockedDeadline.Stop()
	blockedTicker := time.NewTicker(10 * time.Millisecond)
	defer blockedTicker.Stop()
	for {
		var waiters int
		if err := f.db.QueryRow(ctx, `WITH RECURSIVE wait_edges AS (
			SELECT a.pid AS waiter, blocker
			FROM pg_stat_activity a
			CROSS JOIN LATERAL unnest(pg_blocking_pids(a.pid)) AS blockers(blocker)
			WHERE a.datname=current_database()
		), reachable(waiter, blocker) AS (
			SELECT waiter, blocker FROM wait_edges
			UNION
			SELECT r.waiter, e.blocker FROM reachable r JOIN wait_edges e ON e.waiter=r.blocker
		)
		SELECT count(DISTINCT waiter) FROM reachable WHERE blocker=$1::int`, groupPID).Scan(&waiters); err != nil {
			t.Fatal("observe squad waiters")
		}
		if waiters >= 2 {
			break
		}
		select {
		case <-blockedDeadline.C:
			_ = groupTx.Rollback(context.Background())
			for i := 0; i < 2; i++ {
				select {
				case <-results:
				case <-time.After(time.Second):
					i = 2
				}
			}
			t.Fatal("both concurrent removals did not block on the held squad row")
		case <-ctx.Done():
			t.Fatal("concurrent host removal context expired while waiting for squad blockers")
		case <-blockedTicker.C:
		}
	}
	if err := groupTx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal("release squad lock holder")
	}

	var completed [2]result
	for i := range completed {
		select {
		case completed[i] = <-results:
		case <-ctx.Done():
			t.Fatal("concurrent host removal deadlocked or exceeded timeout")
		}
	}

	var removed, refused uuid.UUID
	var refusalErr error
	for _, got := range completed {
		if got.err == nil {
			if removed != uuid.Nil {
				t.Fatal("both concurrent removals succeeded")
			}
			removed = got.id
			continue
		}
		if refused != uuid.Nil {
			t.Fatalf("both concurrent removals were refused: %v", got.err)
		}
		refused = got.id
		refusalErr = got.err
	}
	if removed == uuid.Nil || refused == uuid.Nil {
		t.Fatalf("want exactly one success and one refusal: removed=%s refused=%s", removed, refused)
	}
	assertHostSelectionRequired(t, refusalErr, squad)

	var hosts, bindings, jobs, fRevision, gRevision, selected, selectedRefused, selectedV, enabledV, profiles int
	if err := f.db.QueryRow(t.Context(), `
		SELECT
		  (SELECT count(*) FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id WHERE b.profile_id=$1),
		  (SELECT count(*) FROM profile_node_bindings WHERE profile_id=$1),
		  (SELECT count(*) FROM panel.river_job),
		  (SELECT desired_revision FROM nodes WHERE id=$2),
		  (SELECT desired_revision FROM nodes WHERE id=$3),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$4),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$4 AND host_id=$5),
		  (SELECT count(*) FROM group_hosts WHERE group_id=$4 AND host_id=$6),
		  (SELECT count(*) FROM hosts WHERE id=$6 AND enabled),
		  (SELECT count(*) FROM group_profiles WHERE group_id=$4 AND profile_id=$1)`,
		profile, f.node, g.node, squad, refused, hostV.ID).
		Scan(&hosts, &bindings, &jobs, &fRevision, &gRevision, &selected, &selectedRefused, &selectedV, &enabledV, &profiles); err != nil {
		t.Fatal("read concurrent U2 result", err)
	}
	if hosts != 2 || bindings != 2 || jobs != beforeJobs || fRevision+gRevision != beforeFRevision+beforeGRevision+1 || selected != 1 || selectedRefused != 1 || selectedV != 0 || enabledV != 1 || profiles != 1 {
		t.Fatalf("concurrent refusal changed state: hosts=%d bindings=%d jobs=%d revisions=%d/%d selected=%d selectedRefused=%d selectedV=%d enabledV=%d profiles=%d", hosts, bindings, jobs, fRevision, gRevision, selected, selectedRefused, selectedV, enabledV, profiles)
	}
}

func assertHostSelectionRequired(t *testing.T, err error, squad uuid.UUID) {
	t.Helper()
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Body["error"] != "HOST_SELECTION_REQUIRED" {
		t.Fatalf("wrong last-host refusal: %v", err)
	}
	ids, ok := refusal.Body["squadIds"].([]uuid.UUID)
	if !ok || !slices.Contains(ids, squad) {
		t.Fatal("last-host refusal did not identify the affected squad")
	}
}
