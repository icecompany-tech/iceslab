package users_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type enqueueMembership func(context.Context, pgx.Tx, uuid.UUID) error

func (f enqueueMembership) EnqueueMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	return f(ctx, tx, userID)
}

type membershipFixtureArgs struct {
	UserID uuid.UUID `json:"user_id"`
}

func (membershipFixtureArgs) Kind() string { return "membership_fixture" }

func membershipExec(t *testing.T, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("membership fixture write: %v", err)
	}
}

func seedMembership(t *testing.T, pool *pgxpool.Pool) (user, before, after uuid.UUID) {
	t.Helper()
	user, before, after = uuid.New(), uuid.New(), uuid.New()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id=$1", user); err != nil {
			t.Error("cannot remove synthetic membership user")
		}
		if _, err := pool.Exec(ctx, "DELETE FROM groups WHERE id IN ($1,$2)", before, after); err != nil {
			t.Error("cannot remove synthetic membership squads")
		}
	})
	membershipExec(t, pool, `INSERT INTO users (id, short_id, username, status, subscription_token,
		hysteria_password, amneziawg_private_key, amneziawg_public_key, naive_password, xray_uuid, updated_at)
		VALUES ($1,$2,$3,'disabled',$4,'fixture','fixture','fixture','fixture',$5,'2026-01-01T00:00:00Z')`,
		user, hexOf(4), "membership-"+hexOf(6), hexOf(20), uuid.New())
	membershipExec(t, pool, `INSERT INTO groups (id,name,updated_at) VALUES ($1,$2,now()),($3,$4,now())`,
		before, "membership-"+hexOf(6), after, "membership-"+hexOf(6))
	membershipExec(t, pool, `INSERT INTO group_members (user_id,group_id,created_at) VALUES ($1,$2,'2026-01-01T00:00:00Z')`, user, before)
	return user, before, after
}

type membershipReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func checkMembership(t *testing.T, db membershipReader, user uuid.UUID, want ...uuid.UUID) {
	t.Helper()
	var got []uuid.UUID
	err := db.QueryRow(t.Context(), `SELECT COALESCE(array_agg(group_id ORDER BY group_id), ARRAY[]::uuid[])
		FROM group_members WHERE user_id=$1`, user).Scan(&got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("membership has %d groups, matches expected set: %t, error: %v", len(got), slices.Equal(got, want), err)
	}
}

func TestMembershipWriterRiverTransaction(t *testing.T) {
	pool := testPool(t)
	user, before, after := seedMembership(t, pool)
	ctx := t.Context()
	schema := "membership_river_" + hexOf(6)
	quoted := pgx.Identifier{schema}.Sanitize()
	membershipExec(t, pool, "CREATE SCHEMA "+quoted)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error("cannot remove synthetic River schema")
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
	client, err := river.NewClient(driver, &river.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	jobs := func(db membershipReader, want int) {
		t.Helper()
		var count, valid int
		err := db.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE args=jsonb_build_object('user_id',$1::uuid)) FROM "+quoted+".river_job", user).Scan(&count, &valid)
		if err != nil || count != want || valid != want {
			t.Errorf("River jobs=%d, ID-only jobs=%d, want %d: %v", count, valid, want, err)
		}
	}
	push := func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		_, err := client.InsertTx(ctx, tx, membershipFixtureArgs{UserID: id}, nil)
		return err
	}
	success := users.NewMembershipWriter(pool, enqueueMembership(func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		checkMembership(t, tx, user, after)
		if err := push(ctx, tx, id); err != nil {
			return err
		}
		jobs(tx, 1)
		checkMembership(t, pool, user, before)
		jobs(pool, 0)
		return nil
	}))
	if got, err := success.ReplaceMembership(ctx, user, []uuid.UUID{after}); err != nil || !slices.Equal(got, []uuid.UUID{after}) {
		t.Fatalf("replace membership: %v", err)
	}
	checkMembership(t, pool, user, after)
	jobs(pool, 1)

	rejected := errors.New("synthetic producer rejection")
	failure := users.NewMembershipWriter(pool, enqueueMembership(func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		checkMembership(t, tx, user, before)
		if err := push(ctx, tx, id); err != nil {
			return err
		}
		jobs(tx, 2)
		return rejected
	}))
	if _, err := failure.ReplaceMembership(ctx, user, []uuid.UUID{before}); !errors.Is(err, rejected) || err.Error() != "replace membership failed" {
		t.Fatal("queue failure lost its cause or exposed internal details")
	}
	checkMembership(t, pool, user, after)
	jobs(pool, 1)

	broken, err := river.NewClient(driver, &river.Config{Schema: schema + "_missing"})
	if err != nil {
		t.Fatal(err)
	}
	unavailable := users.NewMembershipWriter(pool, enqueueMembership(func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		_, err := broken.InsertTx(ctx, tx, membershipFixtureArgs{UserID: id}, nil)
		return err
	}))
	if _, err := unavailable.ReplaceMembership(ctx, user, []uuid.UUID{before}); err == nil {
		t.Fatal("replacement succeeded with no River table")
	}
	checkMembership(t, pool, user, after)
	jobs(pool, 1)

	writer := users.NewMembershipWriter(pool, enqueueMembership(push))
	for _, tc := range []struct {
		id  uuid.UUID
		ids []uuid.UUID
		err error
	}{
		{user, []uuid.UUID{after, after}, users.ErrMembershipDuplicate},
		{user, []uuid.UUID{uuid.New(), before}, users.ErrMembershipSquadNotFound},
		{uuid.New(), []uuid.UUID{before}, users.ErrMembershipUserNotFound},
	} {
		if _, err := writer.ReplaceMembership(ctx, tc.id, tc.ids); !errors.Is(err, tc.err) {
			t.Errorf("wanted %v: got %v", tc.err, err)
		}
	}
	checkMembership(t, pool, user, after)
	jobs(pool, 1)

	if _, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{after}); err != nil {
		t.Fatal(err)
	}
	jobs(pool, 2)
	var status string
	var updated time.Time
	if err := pool.QueryRow(ctx, "SELECT status,updated_at FROM users WHERE id=$1", user).Scan(&status, &updated); err != nil ||
		status != "disabled" || !updated.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("membership edit altered unrelated user fields: %v", err)
	}

	membershipExec(t, pool, "UPDATE users SET deleted_at = now() WHERE id=$1", user)
	if _, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{before}); !errors.Is(err, users.ErrMembershipUserNotFound) {
		t.Errorf("deleted user was accepted: %v", err)
	}
	checkMembership(t, pool, user, after)
	jobs(pool, 2)
}

func TestMembershipWriterSystemAllRepair(t *testing.T) {
	pool := testPool(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	membershipExec(t, conn, "CREATE TEMP TABLE users (id uuid PRIMARY KEY, deleted_at timestamptz)")
	membershipExec(t, conn, "CREATE TEMP TABLE groups (id uuid PRIMARY KEY, name text UNIQUE, description text, updated_at timestamptz)")
	membershipExec(t, conn, `CREATE TEMP TABLE group_members (
		user_id uuid REFERENCES users, group_id uuid REFERENCES groups, PRIMARY KEY (group_id, user_id)
	)`)
	user, customAll := uuid.New(), uuid.New()
	membershipExec(t, conn, "INSERT INTO users (id) VALUES ($1)", user)
	membershipExec(t, conn, "INSERT INTO groups (id,name) VALUES ($1,'All')", customAll)
	all := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	writer := users.NewMembershipWriter(conn, enqueueMembership(func(context.Context, pgx.Tx, uuid.UUID) error { return nil }))
	if _, err := writer.ReplaceMembership(t.Context(), user, []uuid.UUID{all}); !errors.Is(err, users.ErrMembershipSquadNotFound) {
		t.Errorf("expected refusal for explicitly missing All: %v", err)
	}
	checkMembership(t, conn, user)
	rejected := errors.New("synthetic queue unavailable")
	failing := users.NewMembershipWriter(conn, enqueueMembership(func(context.Context, pgx.Tx, uuid.UUID) error { return rejected }))
	if _, err := failing.ReplaceMembership(t.Context(), user, nil); !errors.Is(err, rejected) {
		t.Fatalf("expected All repair to fail with the queue: %v", err)
	}
	var allExists bool
	if err := conn.QueryRow(t.Context(), "SELECT EXISTS (SELECT 1 FROM groups WHERE id=$1)", all).Scan(&allExists); err != nil || allExists {
		t.Fatalf("failed enqueue left the All repair in the database: %v", err)
	}
	checkMembership(t, conn, user)
	if got, err := writer.ReplaceMembership(t.Context(), user, nil); err != nil || !slices.Equal(got, []uuid.UUID{all}) {
		t.Fatalf("could not repair All for a legacy user with no groups: %v", err)
	}
	checkMembership(t, conn, user, all)
	var name string
	if err := conn.QueryRow(t.Context(), "SELECT name FROM groups WHERE id=$1", all).Scan(&name); err != nil || name != "All (system)" {
		t.Fatalf("system All repair did not retain the original named squad: %v", err)
	}
	input := []uuid.UUID{customAll, all}
	if got, err := writer.ReplaceMembership(t.Context(), user, input); err != nil || !slices.Equal(got, []uuid.UUID{all, customAll}) ||
		!slices.Equal(input, []uuid.UUID{customAll, all}) {
		t.Fatalf("explicit All plus another squad was not normalized: %v", err)
	}
	checkMembership(t, conn, user, all, customAll)
}

func TestMembershipWriterWaitsForWorkerLock(t *testing.T) {
	pool := testPool(t)
	user, before, after := seedMembership(t, pool)
	ctx := t.Context()
	worker, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Release()
	name := contract.MembershipLockName(user)
	membershipExec(t, worker, "SELECT pg_advisory_lock_shared(hashtextextended($1::text, 0))", name)
	locked := true
	defer func() {
		if locked {
			_, _ = worker.Exec(context.Background(), "SELECT pg_advisory_unlock_shared(hashtextextended($1::text, 0))", name)
		}
	}()

	calls := 0
	writer := users.NewMembershipWriter(pool, enqueueMembership(func(context.Context, pgx.Tx, uuid.UUID) error {
		calls++
		return nil
	}))
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := writer.ReplaceMembership(short, user, []uuid.UUID{after}); !errors.Is(err, context.DeadlineExceeded) || calls != 0 {
		t.Fatalf("writer crossed a worker lock: enqueue calls=%d, error=%v", calls, err)
	}
	checkMembership(t, pool, user, before)

	membershipExec(t, worker, "SELECT pg_advisory_unlock_shared(hashtextextended($1::text, 0))", name)
	locked = false
	if _, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{after}); err != nil || calls != 1 {
		t.Fatalf("writer did not resume after worker unlocked: enqueue calls=%d, error=%v", calls, err)
	}
	checkMembership(t, pool, user, after)
}

func TestMembershipWriterSerializesCompetingReplacements(t *testing.T) {
	pool := testPool(t)
	user, before, after := seedMembership(t, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	firstEntered := make(chan struct{})
	commitFirst := make(chan struct{})
	done := make(chan error, 2)
	first := users.NewMembershipWriter(pool, enqueueMembership(func(ctx context.Context, tx pgx.Tx, _ uuid.UUID) error {
		checkMembership(t, tx, user, after)
		close(firstEntered)
		select {
		case <-commitFirst:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	second := users.NewMembershipWriter(pool, enqueueMembership(func(_ context.Context, tx pgx.Tx, _ uuid.UUID) error {
		checkMembership(t, tx, user, before)
		return nil
	}))
	go func() {
		_, err := first.ReplaceMembership(ctx, user, []uuid.UUID{after})
		done <- err
	}()
	select {
	case <-firstEntered:
	case err := <-done:
		t.Fatalf("first replacement did not enter the transaction: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() {
		_, err := second.ReplaceMembership(ctx, user, []uuid.UUID{before})
		done <- err
	}()
	checkMembership(t, pool, user, before)
	close(commitFirst)
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("concurrent replacement: %v", err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	checkMembership(t, pool, user, before)
}
