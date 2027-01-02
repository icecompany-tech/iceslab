package statspoll

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Two nodes can report the same subscribers in opposite orders. Force a real
// conflict on their traffic rows on both the insert and the update path.
func TestOverlappingNodePolls(t *testing.T) {
	dsn := os.Getenv("STATSPOLL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated postgres")
	}
	defer db.Close()
	nodes := []uuid.UUID{uuid.New(), uuid.New()}
	users := []uuid.UUID{uuid.New(), uuid.New()}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"node_user_usage_history", "node_usage_history", "node_user_traffic_snapshot", "node_minute_traffic"} {
			if _, err := db.Exec(clean, "DELETE FROM "+table+" WHERE node_id=ANY($1::uuid[])", nodes); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.Exec(clean, "DELETE FROM users WHERE id=ANY($1::uuid[])", users); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(clean, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", nodes); err != nil {
			t.Error(err)
		}
	}()
	for i, n := range nodes {
		if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,$4,now())", n, n.String(), n.String()+".invalid", []byte("synthetic")); err != nil {
			t.Fatal(err)
		}
		id := users[i]
		if _, err := db.Exec(ctx, "INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$3,$3,$3,$3,$3,$3,$1,now())", id, id.String()[:16], id.String()); err != nil {
			t.Fatal(err)
		}
	}

	w := NewWriter(db)
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	rows := [2][]User{
		{{UserID: users[0], BytesIn: 1, BytesOut: 2}, {UserID: users[1], BytesIn: 3, BytesOut: 4}},
		{{UserID: users[1], BytesIn: 30, BytesOut: 40}, {UserID: users[0], BytesIn: 10, BytesOut: 20}},
	}
	for round, name := range []string{"insert", "update"} {
		t.Run(name, func(t *testing.T) {
			var claims [2]Claim
			var samples [2]Sample
			for i, node := range nodes {
				when := at.Add(time.Duration(round)*time.Minute + time.Duration(i)*time.Second)
				c, err := w.Claim(ctx, node, &when)
				if err != nil || c == nil {
					t.Fatal("claim", err)
				}
				claims[i] = *c
				samples[i] = Sample{At: when, StartedAt: when, FinishedAt: when, MultiplierTenths: 10, Users: rows[i]}
			}
			// In the update round the older observation commits last.
			first, second := round, 1-round
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if round == 0 {
				// A bad core counter is detected after subscriber writes. Verify
				// those writes existed before rollback, then reuse the same lease.
				bad := samples[first]
				bad.Cores = []Core{{BytesIn: -1}}
				failed := errors.New("expected late failure")
				err := pgx.BeginFunc(ctx, db, func(probe pgx.Tx) error {
					if state, err := w.Apply(ctx, probe, claims[first], bad, nil); err == nil || state != nil {
						return errors.New("invalid core accepted")
					}
					var amount int64
					if err := probe.QueryRow(ctx, "SELECT used_traffic_bytes FROM user_traffic WHERE user_id=$1", users[0]).Scan(&amount); err != nil || amount != 3 {
						return errors.New("failure did not follow traffic writes")
					}
					return failed
				})
				if !errors.Is(err, failed) {
					t.Fatal(err)
				}
			}
			if st, err := w.Apply(ctx, tx, claims[first], samples[first], nil); err != nil || st == nil {
				t.Fatal("first apply", err)
			}
			conn, err := db.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			blocker, waiter := tx.Conn().PgConn().PID(), conn.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() {
				done <- pgx.BeginFunc(ctx, conn, func(other pgx.Tx) error {
					st, err := w.Apply(ctx, other, claims[second], samples[second], nil)
					if err == nil && st == nil {
						return errors.New("second poll lost receipt")
					}
					return err
				})
			}()
			blocked, err := waitForTrafficLock(ctx, db, blocker, waiter)
			if !blocked || err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal("no confirmed overlap", err, <-done)
			}
			commitErr := tx.Commit(ctx)
			if err := <-done; err != nil || commitErr != nil {
				t.Fatal("commits", commitErr, err)
			}
			for i, c := range claims {
				err := pgx.BeginFunc(ctx, db, func(replay pgx.Tx) error {
					st, err := w.Apply(ctx, replay, c, samples[i], nil)
					if st != nil {
						return errors.New("duplicate receipt accepted")
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			for i, node := range nodes {
				var upload, download int64
				err := db.QueryRow(ctx, "SELECT upload_bytes,download_bytes FROM node_usage_history WHERE node_id=$1 AND hour=$2", node, at).Scan(&upload, &download)
				scale := int64(round+1) * []int64{1, 10}[i]
				if err != nil || upload != 4*scale || download != 6*scale {
					t.Fatalf("node %d: hourly upload %d download %d, %v", i, upload, download, err)
				}
			}
			for j, id := range users {
				var used, lifetime int64
				var latest time.Time
				var last uuid.UUID
				want := int64(round+1) * []int64{33, 77}[j]
				err := db.QueryRow(ctx, "SELECT used_traffic_bytes,lifetime_traffic_bytes,online_at,last_connected_node_id FROM user_traffic WHERE user_id=$1", id).Scan(&used, &lifetime, &latest, &last)
				if err != nil || used != want || lifetime != want || !latest.Equal(samples[1].At) || last != nodes[1] {
					t.Fatalf("subscriber %d: used %d lifetime %d want %d, latest node correct %t, %v", j, used, lifetime, want, last == nodes[1], err)
				}
				for i, node := range nodes {
					var in, out int64
					row := rows[i][0]
					if row.UserID != id {
						row = rows[i][1]
					}
					err := db.QueryRow(ctx, "SELECT bytes_in,bytes_out FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2 AND date=$3", node, id, at).Scan(&in, &out)
					if err != nil || in != int64(round+1)*row.BytesIn || out != int64(round+1)*row.BytesOut {
						t.Fatalf("node %d subscriber %d: in %d out %d, %v", i, j, in, out, err)
					}
				}
			}
		})
		if t.Failed() {
			return
		}
	}
}

func waitForTrafficLock(ctx context.Context, db *pgxpool.Pool, blocker, waiter uint32) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		var blocked bool
		err := db.QueryRow(ctx, "SELECT $1::integer = ANY(pg_blocking_pids($2::integer))", blocker, waiter).Scan(&blocked)
		if err != nil || blocked {
			return blocked, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}
