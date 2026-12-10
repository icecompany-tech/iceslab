package users_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type trafficResetJob struct {
	UserID        uuid.UUID `json:"user_id"`
	PreviousBytes int64     `json:"previous_bytes"`
}

func (trafficResetJob) Kind() string { return "traffic_reset_fixture" }

func TestUserWriterResetTrafficAndRiver(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	userID, _, _ := seedMembership(t, pool)
	nodeID, nodeName := uuid.New(), "traffic-reset-"+hexOf(6)
	membershipExec(t, pool, `INSERT INTO nodes (id,name,address,protocol,heartbeat_secret,updated_at)
		VALUES ($1,$2,$3,'xray',$4,now())`, nodeID, nodeName, nodeName+".invalid", []byte("fixture"))
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", nodeID); err != nil {
			t.Error("cannot remove synthetic traffic node")
		}
	})
	now := time.Date(2026, 12, 4, 17, 15, 10, 456789123, time.FixedZone("fixture", 3*60*60))
	previousAt := now.Add(-time.Hour)
	const used = int64(9007199254740993)
	membershipExec(t, pool, "UPDATE users SET status='limited' WHERE id=$1", userID)
	membershipExec(t, pool, `INSERT INTO user_traffic (user_id,used_traffic_bytes,lifetime_traffic_bytes,
		last_traffic_reset_at,online_at,first_connected_at,last_connected_node_id)
		VALUES ($1,$2,$3,$4,$4,$4,$5)`, userID, used, used+19, previousAt, nodeID)

	schema := "traffic_reset_" + hexOf(6)
	quoted := pgx.Identifier{schema}.Sanitize()
	membershipExec(t, pool, "CREATE SCHEMA "+quoted)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error("cannot remove synthetic traffic notification schema")
		}
	})
	driver := riverpgxv5.New(pool)
	migrator, err := rivermigrate.New(driver, &rivermigrate.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	queue, err := river.NewClient(driver, &river.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}

	var events []users.UserUpdateEvent
	reject := true
	failure := errors.New("synthetic traffic notification failure")
	effects := userUpdateEffects(func(ctx context.Context, tx pgx.Tx, event users.UserUpdateEvent) error {
		events = append(events, event)
		if event.TrafficResetPreviousBytes == nil {
			return errors.New("traffic reset missing the previous counter")
		}
		if _, err := queue.InsertTx(ctx, tx, trafficResetJob{
			UserID: event.UserID, PreviousBytes: *event.TrafficResetPreviousBytes,
		}, nil); err != nil {
			return err
		}
		if reject {
			return failure
		}
		return nil
	})
	write := users.NewUserWriter(pool, effects, kernel.FixedClock(now))
	read := users.NewUserWriter(pool, nil, kernel.FixedClock(now))
	before, err := read.UpdateUser(ctx, userID, users.UpdateUserInput{})
	if err != nil {
		t.Fatal(err)
	}
	if failed, err := write.ResetTraffic(ctx, userID); !errors.Is(err, failure) ||
		failed.ID != uuid.Nil || err.Error() != "update user failed" {
		t.Fatalf("queue rejection did not fail the transaction safely: %v", err)
	}
	unchanged, err := read.UpdateUser(ctx, userID, users.UpdateUserInput{})
	if err != nil || !reflect.DeepEqual(before, unchanged) {
		t.Fatalf("queue failure changed traffic, dates or status: %v", err)
	}
	var jobs int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+quoted+".river_job").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("notification was retained after rollback: %d, %v", jobs, err)
	}

	reject = false
	reset, err := write.ResetTraffic(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	stamp := now.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
	if reset.Status != "limited" || reset.UpdatedAt != before.UpdatedAt || reset.LastTrafficResetAt == nil ||
		*reset.LastTrafficResetAt != stamp || reset.TrafficUsedBytes != 0 {
		t.Error("limited reset response did not retain the Fastify pre-resume projection")
	}
	durable, err := read.UpdateUser(ctx, userID, users.UpdateUserInput{})
	if err != nil || durable.Status != "active" || durable.UpdatedAt != stamp ||
		durable.TrafficUsedBytes != 0 || durable.LastTrafficResetAt == nil || *durable.LastTrafficResetAt != stamp {
		t.Fatalf("the status, traffic and timestamps were not durably updated: %v", err)
	}
	durable.Status, durable.UpdatedAt = reset.Status, reset.UpdatedAt
	if !reflect.DeepEqual(durable, reset) {
		t.Error("reply differs from the committed record in fields other than status and user timestamp")
	}
	preserved := reset
	preserved.Status, preserved.UpdatedAt = before.Status, before.UpdatedAt
	preserved.TrafficUsedBytes, preserved.LastTrafficResetAt = before.TrafficUsedBytes, before.LastTrafficResetAt
	if !reflect.DeepEqual(before, preserved) {
		t.Error("reset changed lifetime usage, presence, membership or another unrelated field")
	}

	later := now.Add(time.Second)
	repeat := users.NewUserWriter(pool, effects, kernel.FixedClock(later))
	again, err := repeat.ResetTraffic(ctx, userID)
	if err != nil || again.UpdatedAt != stamp || again.Status != "active" ||
		again.LastTrafficResetAt == nil || *again.LastTrafficResetAt == stamp {
		t.Fatalf("active repeat did not preserve the user timestamp: %v", err)
	}

	legacy, _, _ := seedMembership(t, pool)
	zero, err := write.ResetTraffic(ctx, legacy)
	if err != nil || zero.Status != "disabled" || zero.UpdatedAt != "2026-01-01T00:00:00.000Z" ||
		zero.LastTrafficResetAt == nil || *zero.LastTrafficResetAt != stamp || zero.TrafficUsedBytes != 0 ||
		zero.LifetimeTrafficBytes != 0 || zero.LastOnlineAt != nil || zero.FirstConnectedAt != nil {
		t.Fatalf("legacy disabled user did not get an empty usage row: %v", err)
	}
	membershipExec(t, pool, "UPDATE users SET status='expired' WHERE id=$1", legacy)
	expired, err := write.ResetTraffic(ctx, legacy)
	if err != nil || expired.Status != "expired" || expired.UpdatedAt != zero.UpdatedAt {
		t.Fatalf("expired user was changed by reset: %v", err)
	}
	check, err := read.UpdateUser(ctx, userID, users.UpdateUserInput{})
	if err != nil || !reflect.DeepEqual(check, again) {
		t.Fatalf("reset reply does not match committed readback: %v", err)
	}

	membershipExec(t, pool, "UPDATE users SET deleted_at=now() WHERE id=$1", legacy)
	for _, id := range []uuid.UUID{legacy, uuid.New()} {
		if got, err := write.ResetTraffic(ctx, id); !errors.Is(err, users.ErrMembershipUserNotFound) || got.ID != uuid.Nil {
			t.Error("missing or soft-deleted user was not rejected")
		}
	}
	if _, err := read.ResetTraffic(ctx, userID); !errors.Is(err, users.ErrUserUpdateEffectsMissing) {
		t.Error("reset accepted missing effects")
	}
	want := []int64{used, used, 0, 0, 0}
	if len(events) != len(want) {
		t.Fatalf("unexpected effect count: %d", len(events))
	}
	for i, event := range events {
		got := event.TrafficResetPreviousBytes
		if got == nil || *got != want[i] || event.Changes != nil || (i < 2) != event.ReconcileMembership {
			t.Error("traffic-reset event lost the exact previous count or gained unrelated changes")
		}
		if i < 2 {
			if event.StatusChange == nil || *event.StatusChange != (users.UserStatusChange{From: "limited", To: "active"}) {
				t.Error("limited reset did not carry exactly one resume transition")
			}
		} else if event.StatusChange != nil {
			t.Error("non-limited reset carried a status transition")
		}
	}
	var queued []int64
	if err := pool.QueryRow(ctx, "SELECT array_agg((args->>'previous_bytes')::bigint ORDER BY id) FROM "+
		quoted+".river_job").Scan(&queued); err != nil || !reflect.DeepEqual(queued, want[1:]) {
		t.Fatalf("durable notification arguments disagree with the committed resets: %v", err)
	}
}

func waitTrafficWriter(t *testing.T, ctx context.Context, pool *pgxpool.Pool, blocker int32, query string) {
	t.Helper()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE
			$1 = ANY(pg_blocking_pids(pid)) AND query ~ $2::text)`, blocker, query).Scan(&waiting)
		if err != nil {
			t.Fatal("could not verify the competing traffic writer lock")
		}
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("competing traffic writer never waited")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Match the collector's atomic additive ON CONFLICT update, including first observation.
func addFixtureTraffic(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, id uuid.UUID, delta int64) error {
	_, err := db.Exec(ctx, `INSERT INTO user_traffic (user_id,used_traffic_bytes,lifetime_traffic_bytes)
		VALUES ($1,$2,$2) ON CONFLICT(user_id) DO UPDATE
		SET used_traffic_bytes=user_traffic.used_traffic_bytes+EXCLUDED.used_traffic_bytes,
		    lifetime_traffic_bytes=user_traffic.lifetime_traffic_bytes+EXCLUDED.lifetime_traffic_bytes`, id, delta)
	return err
}

func TestUserWriterResetTrafficOrdersCollectorDeltas(t *testing.T) {
	pool := testPool(t)
	at := kernel.FixedClock(time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC))
	for _, first := range []string{"collector-inserts", "collector-updates", "reset-inserts", "reset-updates"} {
		t.Run(first, func(t *testing.T) {
			id, _, _ := seedMembership(t, pool)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			collectorFirst := first == "collector-inserts" || first == "collector-updates"
			var starting int64
			if first == "collector-updates" || first == "reset-updates" {
				starting = 100
				if err := addFixtureTraffic(ctx, pool, id, starting); err != nil {
					t.Fatal(err)
				}
			}

			release := make(chan struct{})
			unlock := sync.OnceFunc(func() { close(release) })
			defer unlock()
			pid := make(chan int32, 1)
			events := make(chan users.UserUpdateEvent, 1)
			write := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, event users.UserUpdateEvent) error {
				events <- event
				if collectorFirst {
					return nil
				}
				var backend int32
				if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&backend); err != nil {
					return err
				}
				pid <- backend
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}), at)
			type result struct {
				user users.User
				err  error
			}
			done := make(chan result, 1)
			startReset := func() {
				go func() {
					user, err := write.ResetTraffic(ctx, id)
					done <- result{user: user, err: err}
				}()
			}
			const delta int64 = 37
			if collectorFirst {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				var backend int32
				if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&backend); err != nil {
					t.Fatal(err)
				}
				if err := addFixtureTraffic(ctx, tx, id, delta); err != nil {
					t.Fatal(err)
				}
				startReset()
				waitTrafficWriter(t, ctx, pool, backend, "EnsureTrafficRow|LockTrafficUsedBytes")
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				startReset()
				var backend int32
				select {
				case backend = <-pid:
				case failed := <-done:
					t.Fatalf("reset did not reach effects: %v", failed.err)
				case <-ctx.Done():
					t.Fatal("reset did not reach the transaction barrier")
				}
				added := make(chan error, 1)
				go func() { added <- addFixtureTraffic(ctx, pool, id, delta) }()
				waitTrafficWriter(t, ctx, pool, backend, "INSERT INTO user_traffic")
				unlock()
				if err := <-added; err != nil {
					t.Fatal(err)
				}
			}
			reset := <-done
			if reset.err != nil || reset.user.TrafficUsedBytes != 0 {
				t.Fatalf("reset did not return its own zero-usage snapshot: %v", reset.err)
			}
			event := <-events
			wantPrevious, wantUsed := starting, delta
			if collectorFirst {
				wantPrevious, wantUsed = starting+delta, 0
			}
			if event.TrafficResetPreviousBytes == nil || *event.TrafficResetPreviousBytes != wantPrevious {
				t.Error("reset did not report the counter from its position in commit order")
			}
			var used, lifetime int64
			err := pool.QueryRow(ctx, "SELECT used_traffic_bytes,lifetime_traffic_bytes FROM user_traffic WHERE user_id=$1",
				id).Scan(&used, &lifetime)
			if err != nil || used != wantUsed || lifetime != starting+delta {
				t.Fatalf("collector delta was lost or counted in the wrong window: %v", err)
			}
		})
	}
}

func TestUserWriterResetTrafficWaitsForPut(t *testing.T) {
	pool := testPool(t)
	id, _, _ := seedMembership(t, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	membershipExec(t, pool, "UPDATE users SET status='limited' WHERE id=$1", id)
	if err := addFixtureTraffic(ctx, pool, id, 42); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
	pid, release := make(chan int32, 1), make(chan struct{})
	unlock := sync.OnceFunc(func() { close(release) })
	defer unlock()
	put := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, _ users.UserUpdateEvent) error {
		var backend int32
		if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&backend); err != nil {
			return err
		}
		pid <- backend
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}), kernel.FixedClock(at))
	events := make(chan users.UserUpdateEvent, 1)
	reset := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		events <- e
		return nil
	}), kernel.FixedClock(at.Add(time.Second)))
	putDone := make(chan error, 1)
	go func() {
		_, err := put.UpdateUser(ctx, id, users.UpdateUserInput{Status: new("disabled")})
		putDone <- err
	}()
	var backend int32
	select {
	case backend = <-pid:
	case err := <-putDone:
		t.Fatalf("PUT finished before reaching its barrier: %v", err)
	case <-ctx.Done():
		t.Fatal("PUT did not reach its barrier")
	}

	type result struct {
		user users.User
		err  error
	}
	resetDone := make(chan result, 1)
	go func() {
		got, err := reset.ResetTraffic(ctx, id)
		resetDone <- result{user: got, err: err}
	}()
	waitTrafficWriter(t, ctx, pool, backend, "LockMembership")
	unlock()
	if err := <-putDone; err != nil {
		t.Fatal(err)
	}
	got := <-resetDone
	if got.err != nil || got.user.Status != "disabled" || got.user.TrafficUsedBytes != 0 ||
		got.user.UpdatedAt != at.Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("reset overwrote a concurrent disable or failed to clear traffic: %v", got.err)
	}
	event := <-events
	if event.StatusChange != nil || event.ReconcileMembership || event.TrafficResetPreviousBytes == nil ||
		*event.TrafficResetPreviousBytes != 42 {
		t.Error("reset produced a stale resume event after a committed disable")
	}
}
