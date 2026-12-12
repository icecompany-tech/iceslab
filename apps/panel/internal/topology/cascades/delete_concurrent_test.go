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
)

type deletedRoster []uuid.UUID

func (r *deletedRoster) EnqueueInboundSync(_ context.Context, _ pgx.Tx, id uuid.UUID) error {
	*r = append(*r, id)
	return nil
}

func TestDeleteWaitsForTopologyPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated panel database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_panel_test" || (u.RawQuery != "" && u.RawQuery != "sslmode=disable") || u.Fragment != "" {
		t.Fatal("unsafe database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("pool")
	}
	defer db.Close()
	var name string
	if db.QueryRow(ctx, "SELECT current_database()").Scan(&name) != nil || name != "iceslab_panel_test" {
		t.Fatal("wrong database")
	}
	id, a, b := uuid.New(), uuid.New(), uuid.New()
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(clean, "DELETE FROM cascades WHERE id=$1", id); err != nil {
			t.Error("cascade cleanup")
		}
		if _, err := db.Exec(clean, "DELETE FROM nodes WHERE id IN ($1,$2)", a, b); err != nil {
			t.Error("node cleanup")
		}
	}()
	for _, n := range []uuid.UUID{a, b} {
		if _, err = db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", n, n.String(), n.String()+".test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(ctx, "INSERT INTO cascades(id,name,updated_at) VALUES($1,$2,now())", id, id.String()); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "INSERT INTO cascade_hops(id,cascade_id,node_id,position) VALUES(gen_random_uuid(),$1,$2,0)", id, a); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT id FROM cascades WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "UPDATE cascade_hops SET node_id=$2 WHERE cascade_id=$1", id, b); err != nil {
		t.Fatal(err)
	}
	var got deletedRoster
	writer := NewDeleteWriter(db, &got)
	done := make(chan error, 1)
	go func() { done <- writer.Delete(ctx, id) }()
	for {
		var waiting bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("delete finished before edit: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != b {
		t.Fatal("delete did not synchronize the committed roster")
	}
	if !errors.Is(writer.Delete(ctx, id), ErrNoRow) {
		t.Fatal("missing cascade")
	}
}
