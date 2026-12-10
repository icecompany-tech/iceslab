package users_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/resetwindow"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

func TestTrafficResetCalendars(t *testing.T) {
	monday := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, s := range []struct {
		name   string
		minute int
	}{{"day", 5}, {"rolling", 10}, {"week", 15}, {"month", 20}} {
		slot := monday.Add(time.Duration(s.minute) * time.Minute).In(time.FixedZone("fixture", 3*3600))
		if !resetwindow.Valid(s.name, slot) || resetwindow.Valid(s.name, slot.Add(time.Nanosecond)) {
			t.Fatalf("bad boundary for %s", s.name)
		}
	}
	if resetwindow.Valid("week", monday.AddDate(0, 0, 1).Add(15*time.Minute)) || resetwindow.Valid("month", monday.AddDate(0, 0, 1).Add(20*time.Minute)) || resetwindow.Valid("no_reset", monday) {
		t.Fatal("accepted a different calendar")
	}
}

func scheduledFixture(t *testing.T) (*pgxpool.Pool, *river.Client[pgx.Tx]) {
	t.Helper()
	dsn := os.Getenv("ICESLAB_RESET_WINDOW_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated iceslab_reset_window_test PostgreSQL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_reset_window_test" || u.RawQuery != "" {
		t.Fatal("expected dedicated iceslab_reset_window_test on IPv4 loopback")
	}
	if err := schema.BootstrapStand(t.Context(), dsn, os.DirFS(filepath.Join("..", "..", "..", "..", "panel-backend", "prisma", "migrations")), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	queue, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: "panel"})
	if err != nil {
		t.Fatal(err)
	}
	return pool, queue
}

func makeResetSubscriber(t *testing.T, pool *pgxpool.Pool, strategy, status string, slot time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	membershipExec(t, pool, `INSERT INTO users(id,short_id,username,status,traffic_limit_strategy,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,created_at,updated_at)
	VALUES($1,$2,$3,$4,$5,$6,'fixture','fixture','fixture','fixture',$7,$8,$8)`, id, hexOf(4), "reset-"+id.String(), status, strategy, hexOf(20), uuid.New(), slot.Add(-24*time.Hour))
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", id)
		if err != nil {
			t.Error(err)
		}
	})
	return id
}

func TestScheduledTrafficResets(t *testing.T) {
	pool, q := scheduledFixture(t)
	monday := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	at := kernel.FixedClock(monday.Add(2 * time.Hour))
	record := func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
		if e.TrafficResetPreviousBytes == nil {
			return errors.New("missing prior counter")
		}
		if (e.StatusChange != nil) != e.ReconcileMembership {
			return errors.New("inconsistent resume")
		}
		_, err := q.InsertTx(ctx, tx, trafficResetJob{UserID: e.UserID, PreviousBytes: *e.TrafficResetPreviousBytes}, nil)
		return err
	}
	for _, s := range []struct {
		name string
		min  int
	}{{"day", 5}, {"week", 15}, {"month", 20}, {"rolling", 10}} {
		t.Run(s.name, func(t *testing.T) {
			slot := monday.Add(time.Duration(s.min) * time.Minute)
			membershipExec(t, pool, "DELETE FROM panel.traffic_reset_windows WHERE strategy=$1", s.name)
			seen := map[uuid.UUID]users.UserUpdateEvent{}
			w := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
				seen[e.UserID] = e
				return record(ctx, tx, e)
			}), at)
			limited := makeResetSubscriber(t, pool, s.name, "limited", slot)
			missing := makeResetSubscriber(t, pool, s.name, "disabled", slot)
			active := makeResetSubscriber(t, pool, s.name, "active", slot)
			expired := makeResetSubscriber(t, pool, s.name, "expired", slot)
			deleted := makeResetSubscriber(t, pool, s.name, "limited", slot)
			future := makeResetSubscriber(t, pool, s.name, "limited", slot)
			other := makeResetSubscriber(t, pool, "no_reset", "limited", slot)
			membershipExec(t, pool, "UPDATE users SET deleted_at=$2 WHERE id=$1", deleted, slot.Add(-time.Second))
			membershipExec(t, pool, "UPDATE users SET created_at=$2 WHERE id=$1", future, slot.Add(time.Second))
			cut := slot.Add(-30 * 24 * time.Hour)
			const large = int64(9007199254740993)
			membershipExec(t, pool, `INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes,last_traffic_reset_at)
			 VALUES($1,$5,$5,$6),($2,17,30,$7),($3,31,32,NULL),($4,19,23,$8)`, limited, active, expired, other, large, cut.Add(-time.Microsecond), cut, slot)
			n, err := w.ResetTrafficForSchedule(t.Context(), s.name, slot)
			want := 4
			if s.name == "rolling" {
				want = 3
			}
			if err != nil || n != want || len(seen) != want {
				t.Fatalf("reset n=%d events=%d want=%d err=%v", n, len(seen), want, err)
			}
			ev := seen[limited]
			if ev.StatusChange == nil || ev.StatusChange.To != "active" || *ev.TrafficResetPreviousBytes != large || *seen[missing].TrafficResetPreviousBytes != 0 || seen[expired].StatusChange != nil {
				t.Fatal("wrong status or previous counter")
			}
			var rows int
			if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM user_traffic WHERE user_id=$1", missing).Scan(&rows); err != nil || rows != 0 {
				t.Fatal("cron created a missing traffic row")
			}
			if s.name == "rolling" {
				if _, ok := seen[active]; ok {
					t.Fatal("rolling reset included 30-day equality")
				}
			}
			if err := addFixtureTraffic(t.Context(), pool, limited, 41); err != nil {
				t.Fatal(err)
			}
			n, err = w.ResetTrafficForSchedule(t.Context(), s.name, slot)
			if n != 0 || err != nil {
				t.Fatalf("same slot n=%d err=%v", n, err)
			}
			var used, life int64
			var status string
			if err := pool.QueryRow(t.Context(), "SELECT used_traffic_bytes,lifetime_traffic_bytes,status FROM user_traffic JOIN users ON id=user_id WHERE id=$1", limited).Scan(&used, &life, &status); err != nil || used != 41 || life != large+41 || status != "active" {
				t.Fatalf("replay changed billing/status %d %d %s %v", used, life, status, err)
			}
		})
	}

	t.Run("resume page after effect rollback", func(t *testing.T) {
		slot := monday.AddDate(0, 0, 7).Add(5 * time.Minute)
		ids := make([]uuid.UUID, 66)
		for i := range ids {
			ids[i] = makeResetSubscriber(t, pool, "day", "limited", slot)
			if err := addFixtureTraffic(t.Context(), pool, ids[i], 47); err != nil {
				t.Fatal(err)
			}
		}
		calls := 0
		inject := true
		w := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
			calls++
			if err := record(ctx, tx, e); err != nil {
				return err
			}
			if inject && calls == 66 {
				return errors.New("synthetic queue failure")
			}
			return nil
		}), kernel.FixedClock(slot))
		n, err := w.ResetTrafficForSchedule(t.Context(), "day", slot)
		if n != 64 || err == nil {
			t.Fatalf("interrupted n=%d err=%v", n, err)
		}
		var zero, limited int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FILTER(WHERE used_traffic_bytes=0), count(*) FILTER(WHERE status='limited') FROM user_traffic JOIN users ON id=user_id WHERE id=ANY($1::uuid[])`, ids).Scan(&zero, &limited); err != nil || zero != 64 || limited != 2 {
			t.Fatalf("page did not roll back atomically: %d %d %v", zero, limited, err)
		}
		inject = false
		done := make(chan error, 2)
		counts := make(chan int, 2)
		for range 2 {
			go func() { n, err := w.ResetTrafficForSchedule(t.Context(), "day", slot); counts <- n; done <- err }()
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if <-counts+<-counts != 2 {
			t.Fatal("retry did not resume last page exactly once")
		}
		if replayed, err := w.ResetTrafficForSchedule(t.Context(), "day", slot.Add(-24*time.Hour)); err != nil || replayed != 0 {
			t.Fatalf("stale slot ran: %d %v", replayed, err)
		}
		var events, people int
		if err := pool.QueryRow(t.Context(), `SELECT count(*),count(DISTINCT args->>'user_id') FROM panel.river_job WHERE kind='traffic_reset_fixture' AND (args->>'user_id')::uuid=ANY($1::uuid[])`, ids).Scan(&events, &people); err != nil || events != 66 || people != 66 {
			t.Fatalf("River persisted %d events for %d users: %v", events, people, err)
		}
	})

	for i, order := range []string{"collector-inserts", "collector-updates", "reset-inserts", "reset-updates"} {
		t.Run(order, func(t *testing.T) {
			slot := monday.AddDate(0, 0, 10+i).Add(5 * time.Minute)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			id := makeResetSubscriber(t, pool, "day", "limited", slot)
			has := i%2 == 1
			var base int64
			if has {
				base = 100
				if err := addFixtureTraffic(ctx, pool, id, base); err != nil {
					t.Fatal(err)
				}
			}
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			defer release()
			pid := make(chan int32, 1)
			old := make(chan int64, 1)
			w := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
				old <- *e.TrafficResetPreviousBytes
				if i >= 2 {
					var p int32
					if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&p); err != nil {
						return err
					}
					pid <- p
					select {
					case <-hold:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return record(ctx, tx, e)
			}), kernel.FixedClock(slot))
			results := make(chan error, 1)
			start := func() { go func() { _, err := w.ResetTrafficForSchedule(ctx, "day", slot); results <- err }() }
			var expectedOld, expectedUsed = base, int64(37)
			if i < 2 {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				var blocker int32
				if err = tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
					t.Fatal(err)
				}
				if err = addFixtureTraffic(ctx, tx, id, 37); err != nil {
					t.Fatal(err)
				}
				start()
				waitTrafficWriter(t, ctx, pool, blocker, "LockCandidate|LockTrafficUsedBytes")
				if err = tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				expectedOld, expectedUsed = base+37, 0
			} else {
				start()
				var blocker int32
				select {
				case blocker = <-pid:
				case <-ctx.Done():
					t.Fatal("reset never held its locks")
				}
				added := make(chan error, 1)
				go func() { added <- addFixtureTraffic(ctx, pool, id, 37) }()
				waitTrafficWriter(t, ctx, pool, blocker, "INSERT INTO user_traffic")
				release()
				if err := <-added; err != nil {
					t.Fatal(err)
				}
			}
			if err := <-results; err != nil {
				t.Fatal(err)
			}
			if got := <-old; got != expectedOld {
				t.Fatalf("previous %d want %d", got, expectedOld)
			}
			var used, life int64
			if err := pool.QueryRow(ctx, "SELECT used_traffic_bytes,lifetime_traffic_bytes FROM user_traffic WHERE user_id=$1", id).Scan(&used, &life); err != nil || used != expectedUsed || life != base+37 {
				t.Fatalf("lost billing %d %d %v", used, life, err)
			}
		})
	}
	t.Run("new slot finishes failed first page", func(t *testing.T) {
		slot := monday.AddDate(0, 0, 30).Add(5 * time.Minute)
		id := makeResetSubscriber(t, pool, "day", "limited", slot)
		if err := addFixtureTraffic(t.Context(), pool, id, 97); err != nil {
			t.Fatal(err)
		}
		fail := true
		w := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
			if fail {
				return errors.New("first page failed")
			}
			return record(ctx, tx, e)
		}), kernel.FixedClock(slot.Add(24*time.Hour)))
		if n, err := w.ResetTrafficForSchedule(t.Context(), "day", slot); n != 0 || err == nil {
			t.Fatalf("failed first page n=%d err=%v", n, err)
		}
		fail = false
		if n, err := w.ResetTrafficForSchedule(t.Context(), "day", slot.Add(24*time.Hour)); n != 1 || err != nil {
			t.Fatalf("new slot n=%d err=%v", n, err)
		}
		var bytes []int64
		if err := pool.QueryRow(t.Context(), `SELECT array_agg((args->>'previous_bytes')::bigint ORDER BY id) FROM panel.river_job WHERE kind='traffic_reset_fixture' AND args->>'user_id'=$1`, id.String()).Scan(&bytes); err != nil || len(bytes) != 2 || bytes[0] != 97 || bytes[1] != 0 {
			t.Fatalf("wrong previous counters for both windows: %v %v", bytes, err)
		}
	})

}
