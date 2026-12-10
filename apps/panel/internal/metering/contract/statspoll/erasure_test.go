package statspoll

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestErasureFencesLatePolls(t *testing.T) {
	dsn := os.Getenv("STATSPOLL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("open synthetic database")
	}
	defer db.Close()
	for _, erasesFirst := range []bool{true, false} {
		name := "poll first"
		if erasesFirst {
			name = "erasure first"
		}
		t.Run(name, func(t *testing.T) {
			gone, kept, node := uuid.New(), uuid.New(), uuid.New()
			exec := func(q string, args ...any) {
				t.Helper()
				if _, e := db.Exec(ctx, q, args...); e != nil {
					t.Fatal(e)
				}
			}
			exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,$4,now())", node, node.String(), node.String()+".invalid", []byte("synthetic"))
			defer func() {
				for _, tab := range []string{"node_user_usage_history", "node_user_traffic_snapshot", "node_usage_history", "node_minute_traffic"} {
					exec("DELETE FROM "+tab+" WHERE node_id=$1", node)
				}
				exec("DELETE FROM users WHERE id=ANY($1::uuid[])", []uuid.UUID{gone, kept})
				exec("DELETE FROM nodes WHERE id=$1", node)
			}()
			for _, id := range []uuid.UUID{gone, kept} {
				exec("INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$3,$3,$3,$3,$3,$3,$1,now())", id, id.String()[:16], id.String())
			}
			w := NewWriter(db)
			at := time.Date(2026, 12, 10, 14, 30, 0, 0, time.UTC)
			yes, no := true, false
			sample := Sample{At: at, StartedAt: at, FinishedAt: at, Uptime: 60, MultiplierTenths: 10, Cumulative: true, Users: []User{{gone, "xray", "xray", 100, 200, &yes}, {kept, "hysteria", "hysteria", 4, 6, &no}}, Cores: []Core{{"hysteria", "hysteria", 100, 50, false, false}}}
			claim, e := w.Claim(ctx, node, &at)
			if e != nil || claim == nil {
				t.Fatal("could not claim", e)
			}
			start := func() pgx.Tx {
				tx, e := db.Begin(ctx)
				if e != nil {
					t.Fatal(e)
				}
				return tx
			}
			poll, erase := start(), start()
			defer poll.Rollback(ctx)
			defer erase.Rollback(ctx)
			eraseRow := func() error {
				// Same user lock and snapshot deletion order as the retention transaction.
				var id uuid.UUID
				if e := erase.QueryRow(ctx, "SELECT id FROM users WHERE id=$1 FOR UPDATE", gone).Scan(&id); e != nil {
					return e
				}
				if e := meter.ForgetErasedUserSnapshots(ctx, erase, []uuid.UUID{gone}); e != nil {
					return e
				}
				_, e := erase.Exec(ctx, "DELETE FROM users WHERE id=$1", gone)
				return e
			}
			apply := func() error {
				st, e := w.Apply(ctx, poll, *claim, sample, nil)
				if e == nil && st == nil {
					return errors.New("poll receipt lost")
				}
				return e
			}
			first, last := poll, erase
			f, g := apply, eraseRow
			if erasesFirst {
				first, last = erase, poll
				f, g = eraseRow, apply
			}
			if e = f(); e != nil {
				t.Fatal(e)
			}
			done := make(chan error, 1)
			go func() { done <- g() }()
			deadline := time.Now().Add(8 * time.Second)
			blocked := false
			for time.Now().Before(deadline) {
				if e = db.QueryRow(ctx, "SELECT $1::integer = ANY(pg_blocking_pids($2::integer))", first.Conn().PgConn().PID(), last.Conn().PgConn().PID()).Scan(&blocked); e != nil {
					t.Fatal(e)
				}
				if blocked {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !blocked {
				_ = first.Rollback(ctx)
				<-done
				t.Fatal("transactions did not serialize on the erased user")
			}
			if e = first.Commit(ctx); e != nil {
				t.Fatal(e)
			}
			if e = <-done; e != nil {
				t.Fatal(e)
			}
			if e = last.Commit(ctx); e != nil {
				t.Fatal(e)
			}
			// A later legacy report still includes an erased id. Its bytes belong to
			// the node aggregate, and nothing is written against the erased id.
			at = at.Add(10 * time.Second)
			sample = Sample{At: at, StartedAt: at, FinishedAt: at, Uptime: 70, MultiplierTenths: 10, Users: []User{{gone, "", "", 9, 11, nil}, {kept, "", "", 5, 7, nil}}}
			claim, e = w.Claim(ctx, node, &at)
			if e != nil || claim == nil {
				t.Fatal(e)
			}
			poll = start()
			defer poll.Rollback(ctx)
			if e = apply(); e != nil {
				t.Fatal(e)
			}
			if e = poll.Commit(ctx); e != nil {
				t.Fatal(e)
			}
			check := func(q string, id uuid.UUID, want int64) {
				t.Helper()
				var v int64
				if e := db.QueryRow(ctx, q, id).Scan(&v); e != nil || v != want {
					t.Fatalf("count=%d want=%d: %v", v, want, e)
				}
			}
			check("SELECT count(*) FROM users WHERE id=$1", gone, 0)
			check("SELECT count(*) FROM node_user_traffic_snapshot WHERE user_id=$1", gone, 0)
			check("SELECT count(*) FROM user_traffic WHERE user_id=$1", gone, 0)
			check("SELECT count(*) FROM node_user_usage_history WHERE user_id=$1", gone, 0)
			check("SELECT used_traffic_bytes FROM user_traffic WHERE user_id=$1", kept, 22)
			check("SELECT upload_bytes+download_bytes FROM node_usage_history WHERE node_id=$1", node, 182)
		})
	}
}
