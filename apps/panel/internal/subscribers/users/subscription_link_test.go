package users_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/cryptotest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type linkClock func() time.Time

func (c linkClock) Now() time.Time { return c() }

type linkUpdateJob struct {
	UserID  uuid.UUID `json:"user_id"`
	Changes []string  `json:"changes"`
}

func (linkUpdateJob) Kind() string { return "subscription_link_fixture" }

func TestUserWriterSubscriptionLinksAndRiver(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	id, first, second := seedMembership(t, pool)
	if first.String() < second.String() {
		first, second = second, first
	}
	// Prisma's group include has no sort. Keep the same read order as the
	// existing Go user edit, even when it differs from UUID order.
	membershipExec(t, pool, "DELETE FROM group_members WHERE user_id=$1", id)
	membershipExec(t, pool, "INSERT INTO group_members (user_id,group_id) VALUES ($1,$2),($1,$3)", id, first, second)
	at := time.Date(2026, 12, 4, 16, 51, 12, 345678901, time.FixedZone("fixture", 3*60*60))
	nodeID, nodeName := uuid.New(), "subscription-fixture-"+hexOf(6)
	membershipExec(t, pool, `INSERT INTO nodes (id,name,address,protocol,heartbeat_secret,updated_at)
		VALUES ($1,$2,$3,'xray',$4,now())`, nodeID, nodeName, nodeName+".invalid", []byte("fixture"))
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", nodeID); err != nil {
			t.Error("cannot remove synthetic node")
		}
	})
	membershipExec(t, pool, `INSERT INTO user_traffic (user_id,used_traffic_bytes,lifetime_traffic_bytes,
		last_traffic_reset_at,online_at,first_connected_at,last_connected_node_id)
		VALUES ($1,301,405,$2,$2,$2,$3)`, id, at, nodeID)
	read := users.NewUserWriter(pool, nil, kernel.FixedClock(at))
	before, err := read.UpdateUser(ctx, id, users.UpdateUserInput{})
	if err != nil || !slices.Equal(before.GroupIDs, []uuid.UUID{first, second}) ||
		before.TrafficUsedBytes != 301 || before.LifetimeTrafficBytes != 405 ||
		before.LastOnlineAt == nil || before.FirstConnectedAt == nil || before.LastTrafficResetAt == nil ||
		before.LastConnectedNodeID == nil || *before.LastConnectedNodeID != nodeID ||
		before.LastConnectedNodeName == nil || *before.LastConnectedNodeName != nodeName {
		t.Fatalf("expected existing DTO groups and traffic: %v", err)
	}

	schema := "subscription_link_" + hexOf(6)
	quoted := pgx.Identifier{schema}.Sanitize()
	membershipExec(t, pool, "CREATE SCHEMA "+quoted)
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error("cannot remove synthetic notification schema")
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
	reject := false
	writer := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, event users.UserUpdateEvent) error {
		events = append(events, event)
		if _, err := queue.InsertTx(ctx, tx, linkUpdateJob{UserID: event.UserID, Changes: event.Changes}, nil); err != nil {
			return err
		}
		if reject {
			return errors.New("synthetic queue failure " + before.SubscriptionToken)
		}
		return nil
	}), linkClock(func() time.Time { return at }))

	checkTimestamp := func(got users.User, revoked bool) {
		t.Helper()
		want := at.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
		if got.UpdatedAt != want || revoked && (got.SubRevokedAt == nil || *got.SubRevokedAt != want) ||
			!revoked && got.SubRevokedAt != nil {
			t.Error("updated or revoked timestamp did not match the UTC millisecond operation time")
		}
		base := got
		base.SubRevokedAt, base.UpdatedAt, base.SubscriptionToken = before.SubRevokedAt, before.UpdatedAt, before.SubscriptionToken
		if !reflect.DeepEqual(base, before) {
			t.Error("link write altered another DTO field")
		}
	}
	for range 2 {
		at = at.Add(time.Second)
		revoked, err := writer.RevokeSubscription(ctx, id)
		if err != nil || revoked.SubscriptionToken != before.SubscriptionToken {
			t.Fatalf("revoke did not keep the existing token: %v", err)
		}
		checkTimestamp(revoked, true)
	}
	at = at.Add(time.Second)
	rotated, err := writer.RotateSubscription(ctx, id)
	raw, decodeErr := base64.RawURLEncoding.DecodeString(rotated.SubscriptionToken)
	if err != nil || decodeErr != nil || len(raw) != 32 || len(rotated.SubscriptionToken) != 43 ||
		rotated.SubscriptionToken == before.SubscriptionToken {
		t.Fatalf("rotate did not return a new 32-byte base64url token: %v", err)
	}
	checkTimestamp(rotated, false)

	var old, current int
	err = pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE subscription_token=$1),
		count(*) FILTER (WHERE subscription_token=$2) FROM users WHERE id=$3`,
		before.SubscriptionToken, rotated.SubscriptionToken, id).Scan(&old, &current)
	if err != nil || old != 0 || current != 1 {
		t.Fatalf("lookup of old and current tokens was not switched: %v", err)
	}

	reject = true
	at = at.Add(time.Second)
	for _, op := range []func(context.Context, uuid.UUID) (users.User, error){writer.RevokeSubscription, writer.RotateSubscription} {
		got, err := op(ctx, id)
		if err == nil || got.ID != uuid.Nil || strings.Contains(err.Error(), before.SubscriptionToken) || errors.Unwrap(err) != nil {
			t.Error("failed queue did not return a safe, empty result")
		}
	}
	after, err := read.UpdateUser(ctx, id, users.UpdateUserInput{})
	if err != nil || !reflect.DeepEqual(after, rotated) {
		t.Fatalf("an operation survived queue rollback: %v", err)
	}
	if _, err := read.RotateSubscription(ctx, id); !errors.Is(err, users.ErrUserUpdateEffectsMissing) {
		t.Error("rotate accepted a missing effects port")
	}

	var jobCount int
	var args []string
	err = pool.QueryRow(ctx, "SELECT count(*),array_agg(args::text ORDER BY id) FROM "+quoted+".river_job").Scan(&jobCount, &args)
	if err != nil || jobCount != 3 {
		t.Fatalf("expected just three committed notification jobs: %v", err)
	}
	for _, raw := range args {
		if strings.Contains(raw, before.SubscriptionToken) || strings.Contains(raw, rotated.SubscriptionToken) {
			t.Error("notification carried subscription credentials")
		}
	}
	want := [][]string{{"subRevokedAt"}, {"subRevokedAt"}, {"subscriptionToken", "subRevokedAt"},
		{"subRevokedAt"}, {"subscriptionToken", "subRevokedAt"}}
	if len(events) != len(want) {
		t.Fatalf("unexpected number of effect calls: %d", len(events))
	}
	for i, event := range events {
		if event.UserID != id || !slices.Equal(event.Changes, want[i]) || event.ReconcileMembership || event.StatusChange != nil {
			t.Error("subscription event changed membership/status or contained unexpected fields")
		}
	}

	membershipExec(t, pool, "UPDATE users SET deleted_at=now() WHERE id=$1", id)
	for _, absent := range []uuid.UUID{id, uuid.New()} {
		for _, op := range []func(context.Context, uuid.UUID) (users.User, error){writer.RevokeSubscription, writer.RotateSubscription} {
			if got, err := op(ctx, absent); !errors.Is(err, users.ErrMembershipUserNotFound) || got.ID != uuid.Nil {
				t.Error("deleted or unknown user was not rejected")
			}
		}
	}
	if len(events) != len(want) {
		t.Error("deleted or unknown user emitted an event")
	}
}

func TestUserWriterSubscriptionTokenCollisions(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	target, _, _ := seedMembership(t, pool)
	conflict, _, _ := seedMembership(t, pool)
	third, _, _ := seedMembership(t, pool)
	const seed = 5721
	cryptotest.SetGlobalRandom(t, seed)
	candidates := make([]string, 3)
	for i := range candidates {
		var raw [32]byte
		_, _ = rand.Read(raw[:])
		candidates[i] = base64.RawURLEncoding.EncodeToString(raw[:])
	}
	// First collides with the user's current token, second with a different
	// (soft-deleted) user. Only the third can change the current link.
	membershipExec(t, pool, "UPDATE users SET subscription_token=$2 WHERE id=$1", target, candidates[0])
	membershipExec(t, pool, "UPDATE users SET subscription_token=$2, deleted_at=now() WHERE id=$1", conflict, candidates[1])
	effects := 0
	writer := users.NewUserWriter(pool, userUpdateEffects(func(context.Context, pgx.Tx, users.UserUpdateEvent) error {
		effects++
		return nil
	}), kernel.FixedClock(time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)))
	cryptotest.SetGlobalRandom(t, seed)
	got, err := writer.RotateSubscription(ctx, target)
	if err != nil || got.SubscriptionToken != candidates[2] || effects != 1 {
		t.Fatalf("real token uniqueness collision did not retry exactly once per candidate: %v", err)
	}

	membershipExec(t, pool, "UPDATE users SET subscription_token=$2 WHERE id=$1", third, candidates[0])
	cryptotest.SetGlobalRandom(t, seed)
	failed, err := writer.RotateSubscription(ctx, target)
	if !errors.Is(err, users.ErrSubscriptionTokenCollision) || failed.ID != uuid.Nil || effects != 1 ||
		errors.Unwrap(err) != nil {
		t.Fatal("collision exhaustion was not safely reported")
	}
	read := users.NewUserWriter(pool, nil, kernel.SystemClock{})
	after, err := read.UpdateUser(ctx, target, users.UpdateUserInput{})
	if err != nil || !reflect.DeepEqual(got, after) {
		t.Fatalf("collision exhaustion changed the user: %v", err)
	}
}

func TestUserWriterSubscriptionSerializesWithPutAndRotate(t *testing.T) {
	pool := testPool(t)
	for _, pair := range [][2]string{{"put", "revoke"}, {"rotate", "put"}, {"revoke", "rotate"}, {"rotate", "revoke"}} {
		t.Run(pair[0]+"-then-"+pair[1], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			id, _, _ := seedMembership(t, pool)
			at := time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC)
			read := users.NewUserWriter(pool, nil, kernel.FixedClock(at))
			initial, err := read.UpdateUser(ctx, id, users.UpdateUserInput{})
			if err != nil {
				t.Fatal(err)
			}

			entered, release := make(chan struct{}), make(chan struct{})
			unlock := sync.OnceFunc(func() { close(release) })
			defer unlock()
			holding := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, _ pgx.Tx, _ users.UserUpdateEvent) error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}), kernel.FixedClock(at))
			follow := users.NewUserWriter(pool, userUpdateEffects(func(context.Context, pgx.Tx, users.UserUpdateEvent) error {
				return nil
			}), kernel.FixedClock(at.Add(time.Second)))

			type writeResult struct {
				user users.User
				err  error
			}
			start := func(w *users.UserWriter, name string) <-chan writeResult {
				result := make(chan writeResult, 1)
				go func() {
					var got users.User
					var err error
					switch name {
					case "put":
						got, err = w.UpdateUser(ctx, id, users.UpdateUserInput{Description: field("concurrent edit")})
					case "revoke":
						got, err = w.RevokeSubscription(ctx, id)
					case "rotate":
						got, err = w.RotateSubscription(ctx, id)
					}
					result <- writeResult{user: got, err: err}
				}()
				return result
			}
			first := start(holding, pair[0])
			select {
			case <-entered:
			case prematurely := <-first:
				t.Fatalf("first writer finished before reaching effects: %v", prematurely.err)
			case <-ctx.Done():
				t.Fatal("first writer did not reach its transaction barrier")
			}
			second := start(follow, pair[1])
			for {
				var waiting bool
				err := pool.QueryRow(ctx, `
					SELECT EXISTS (
					  SELECT 1 FROM pg_locks
					  WHERE locktype='advisory' AND NOT granted AND objsubid=1
					    AND classid::bigint = ((hashtextextended($1::text, 0) >> 32) & 4294967295)
					    AND objid::bigint = (hashtextextended($1::text, 0) & 4294967295)
					)`, contract.MembershipLockName(id)).Scan(&waiting)
				if err != nil {
					t.Fatal("follower did not queue on the writer's per-user lock")
				}
				if waiting {
					break
				}
				select {
				case prematurely := <-second:
					t.Fatalf("second writer bypassed the first transaction: %v", prematurely.err)
				case <-ctx.Done():
					t.Fatal("no blocked transaction on the same user")
				case <-time.After(10 * time.Millisecond):
				}
			}
			unlock()
			older, newer := <-first, <-second
			if older.err != nil || newer.err != nil {
				t.Fatalf("serialized writers failed: %v / %v", older.err, newer.err)
			}
			if (older.user.SubRevokedAt != nil) != (pair[0] == "revoke") {
				t.Error("the first response did not represent its own committed write")
			}
			final, err := read.UpdateUser(ctx, id, users.UpdateUserInput{})
			if err != nil || !reflect.DeepEqual(newer.user, final) {
				t.Fatalf("the second response disagreed with committed readback: %v", err)
			}
			wantRotated := slices.Contains(pair[:], "rotate")
			wantEdited := slices.Contains(pair[:], "put")
			if (final.SubscriptionToken != initial.SubscriptionToken) != wantRotated ||
				(final.Description != nil) != wantEdited ||
				(final.SubRevokedAt != nil) != (pair[1] == "revoke") {
				t.Error("concurrent edit lost the latest revoke, rotate, or PUT")
			}
		})
	}
}
