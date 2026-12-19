package users_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type userUpdateEffects func(context.Context, pgx.Tx, users.UserUpdateEvent) error

func (f userUpdateEffects) EnqueueUserUpdate(ctx context.Context, tx pgx.Tx, event users.UserUpdateEvent) error {
	return f(ctx, tx, event)
}

func field[T any](v T) users.Field[T] {
	return users.Field[T]{Set: true, Value: &v}
}

func TestUserWriterMixedUpdateAndRiverRollback(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	preset := uuid.New()
	membershipExec(t, pool, "INSERT INTO routing_presets (id,name,updated_at) VALUES ($1,$2,now())", preset, "user-update-"+hexOf(6))
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM routing_presets WHERE id=$1", preset); err != nil {
			t.Error("cannot remove fixture preset")
		}
	})
	user, before, after := seedMembership(t, pool)
	membershipExec(t, pool, "UPDATE users SET routing_preset='ru-split' WHERE id=$1", user)
	now := time.Date(2026, 12, 3, 9, 20, 30, 0, time.UTC)
	membershipExec(t, pool, `INSERT INTO user_traffic (user_id, used_traffic_bytes, lifetime_traffic_bytes,
		last_traffic_reset_at, online_at, first_connected_at) VALUES ($1,3,4,$2,$2,$2)`, user, now)

	schema := "user_update_" + hexOf(6)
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
	queue, err := river.NewClient(driver, &river.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	var events []users.UserUpdateEvent
	reject := errors.New("synthetic rejection after enqueue")
	fail := true
	effect := userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
		events = append(events, e)
		checkMembership(t, tx, user, after)
		checkMembership(t, pool, user, before)
		if _, err := queue.InsertTx(ctx, tx, membershipFixtureArgs{UserID: e.UserID}, nil); err != nil {
			return err
		}
		if fail {
			return reject
		}
		return nil
	})
	writer := users.NewUserWriter(pool, effect, kernel.FixedClock(now))
	in := users.UpdateUserInput{
		Status: new("active"), TrafficLimitGb: field(int64(1)), TrafficLimitStrategy: new("week"),
		ExpireAt: field(now.Add(time.Hour)), HwidDeviceLimit: field(int32(0)),
		Description: field("description"), Tag: field("tag"), TelegramID: field(int64(9007199254740993)),
		Email: field("fixture@example.invalid"), CustomRoutingPresetID: field(preset),
		GroupIDs: new([]uuid.UUID{after}), EnabledProtocols: new([]string{"xray", "hysteria", "xray"}),
	}
	if result, err := writer.UpdateUser(ctx, user, in); !errors.Is(err, reject) || err.Error() != "update user failed" || result.ID != uuid.Nil {
		t.Fatalf("queue rejection: result exposed=%t, error=%v", result.ID != uuid.Nil, err)
	}

	read := users.NewUserWriter(pool, nil, kernel.FixedClock(now))
	unchanged, err := read.UpdateUser(ctx, user, users.UpdateUserInput{})
	if err != nil || unchanged.Status != "disabled" || unchanged.Description != nil || unchanged.CustomRoutingPresetID != nil ||
		unchanged.RoutingPreset == nil || *unchanged.RoutingPreset != "ru-split" || !slices.Equal(unchanged.GroupIDs, []uuid.UUID{before}) {
		t.Fatalf("initial record changed during rollback: %v", err)
	}
	checkJobs := func(want int) {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+quoted+".river_job").Scan(&count); err != nil || count != want {
			t.Errorf("durable jobs=%d, want %d: %v", count, want, err)
		}
	}
	checkJobs(0)

	fail = false
	got, err := writer.UpdateUser(ctx, user, in)
	if err != nil {
		t.Fatal(err)
	}
	checkJobs(1)
	checkMembership(t, pool, user, after)
	wantChanges := []string{"status", "trafficLimitBytes", "trafficLimitStrategy", "expireAt", "hwidDeviceLimit",
		"routingPreset", "customRoutingPresetId", "description", "tag", "telegramId", "email", "groupIds", "enabledProtocols"}
	if len(events) != 2 {
		t.Fatalf("expected one port call per attempt, got %d", len(events))
	}
	for _, e := range events {
		if e.UserID != user || !slices.Equal(e.Changes, wantChanges) || !e.ReconcileMembership ||
			e.StatusChange == nil || *e.StatusChange != (users.UserStatusChange{From: "disabled", To: "active"}) {
			t.Errorf("incorrect combined event: %+v", e)
		}
	}
	if got.ID != user || got.Status != "active" || got.TrafficLimitBytes == nil || *got.TrafficLimitBytes != 1<<30 ||
		got.TrafficLimitStrategy != "week" || got.HwidDeviceLimit == nil || *got.HwidDeviceLimit != 0 ||
		got.ExpireAt == nil || *got.ExpireAt != now.Add(time.Hour).Format("2006-01-02T15:04:05.000Z") ||
		got.Description == nil || *got.Description != "description" || got.Tag == nil || *got.Tag != "tag" ||
		got.Email == nil || *got.Email != "fixture@example.invalid" || got.TelegramID == nil || *got.TelegramID != "9007199254740993" ||
		got.RoutingPreset != nil || got.CustomRoutingPresetID == nil || *got.CustomRoutingPresetID != preset ||
		!slices.Equal(got.GroupIDs, []uuid.UUID{after}) || !slices.Equal(got.EnabledProtocols, *in.EnabledProtocols) ||
		got.SubscriptionToken != unchanged.SubscriptionToken || got.TrafficUsedBytes != 3 || got.LifetimeTrafficBytes != 4 ||
		got.LastOnlineAt == nil || got.FirstConnectedAt == nil || got.LastTrafficResetAt == nil {
		t.Error("PUT result does not match the mixed edit and existing traffic")
	}

	broken, err := river.NewClient(driver, &river.Config{Schema: schema + "_missing"})
	if err != nil {
		t.Fatal(err)
	}
	brokenWriter := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
		_, err := broken.InsertTx(ctx, tx, membershipFixtureArgs{UserID: e.UserID}, nil)
		return err
	}), kernel.FixedClock(now.Add(time.Minute)))
	_, err = brokenWriter.UpdateUser(ctx, user, users.UpdateUserInput{
		Status: new("disabled"), GroupIDs: new([]uuid.UUID{before}),
	})
	if err == nil || err.Error() != "update user failed" {
		t.Fatalf("expected safe failure for missing queue storage: %v", err)
	}
	checkJobs(1)
	checkMembership(t, pool, user, after)
	afterFailure, err := read.UpdateUser(ctx, user, users.UpdateUserInput{})
	if err != nil || afterFailure.Status != got.Status || afterFailure.UpdatedAt != got.UpdatedAt {
		t.Fatalf("queue outage changed status or timestamp: %v", err)
	}

	// Exercise explicit clears after the successful mixed edit.
	clear := users.NewUserWriter(pool, userUpdateEffects(func(context.Context, pgx.Tx, users.UserUpdateEvent) error {
		return nil
	}), kernel.FixedClock(now))
	got, err = clear.UpdateUser(ctx, user, users.UpdateUserInput{
		TrafficLimitGb: users.Field[int64]{Set: true}, ExpireAt: users.Field[time.Time]{Set: true},
		HwidDeviceLimit: users.Field[int32]{Set: true}, Description: users.Field[string]{Set: true},
		Tag: users.Field[string]{Set: true}, Email: users.Field[string]{Set: true},
		TelegramID: users.Field[int64]{Set: true}, CustomRoutingPresetID: users.Field[uuid.UUID]{Set: true},
		EnabledProtocols: new([]string{}),
	})
	if err != nil || got.TrafficLimitBytes != nil || got.ExpireAt != nil || got.HwidDeviceLimit != nil ||
		got.Description != nil || got.Tag != nil || got.Email != nil || got.TelegramID != nil ||
		got.CustomRoutingPresetID != nil || got.EnabledProtocols == nil || len(got.EnabledProtocols) != 0 {
		t.Errorf("explicit nullable clears or empty protocol array failed: %v", err)
	}
}

func TestQuotaIncreaseRefreshesOnlyAfterCommit(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	user, _, _ := seedMembership(t, pool)
	membershipExec(t, pool, "UPDATE users SET status='limited',traffic_limit_bytes=$2 WHERE id=$1", user, int64(1<<30))
	membershipExec(t, pool, "INSERT INTO user_traffic (user_id,used_traffic_bytes) VALUES ($1,$2)", user, int64(1<<30))
	fail, refreshes := true, 0
	writer := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, event users.UserUpdateEvent) error {
		if !event.ReconcileMembership || event.StatusChange == nil || event.StatusChange.From != "limited" || event.StatusChange.To != "active" {
			t.Fatal("missing node reconciliation on quota increase")
		}
		if fail {
			return errors.New("synthetic queue failure")
		}
		return nil
	}), kernel.SystemClock{})
	writer.OnAccessCommitted = func() {
		refreshes++
		var ok bool
		err := pool.QueryRow(ctx, "SELECT status='active' AND traffic_limit_bytes=$2 FROM users WHERE id=$1", user, int64(2<<30)).Scan(&ok)
		if err != nil || !ok {
			t.Fatal("publisher woke before new quota was visible")
		}
	}
	edit := users.UpdateUserInput{TrafficLimitGb: field(int64(2))}
	if _, err := writer.UpdateUser(ctx, user, edit); err == nil || refreshes != 0 {
		t.Fatal("rolled-back update reached the publisher")
	}
	fail = false
	got, err := writer.UpdateUser(ctx, user, edit)
	if err != nil || got.Status != "active" || refreshes != 1 {
		t.Fatalf("quota increase: %v, status %q, refreshes %d", err, got.Status, refreshes)
	}
}

func TestUserWriterStatusAndRejectPrecedence(t *testing.T) {
	pool := testPool(t)
	user, before, _ := seedMembership(t, pool)
	now := time.Date(2026, 12, 3, 9, 20, 30, 0, time.UTC)
	membershipExec(t, pool, "INSERT INTO user_traffic (user_id,used_traffic_bytes) VALUES ($1,$2)", user, int64(1<<30))
	var events []users.UserUpdateEvent
	writer := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		events = append(events, e)
		return nil
	}), kernel.FixedClock(now))
	ctx := t.Context()
	atLimit := users.UpdateUserInput{Status: new("active"), ExpireAt: field(now), TrafficLimitGb: field(int64(1))}
	got, err := writer.UpdateUser(ctx, user, atLimit)
	if err != nil || got.Status != "limited" {
		t.Fatalf("expiry equality must allow quota check at exact limit: %v, %q", err, got.Status)
	}
	got, err = writer.UpdateUser(ctx, user, users.UpdateUserInput{TrafficLimitGb: users.Field[int64]{Set: true}})
	if err != nil || got.Status != "active" {
		t.Fatalf("clearing quota should resume limited user at expiry equality: %v, %q", err, got.Status)
	}
	got, err = writer.UpdateUser(ctx, user, users.UpdateUserInput{Status: new("active"), ExpireAt: field(now.Add(-time.Millisecond)), TrafficLimitGb: field(int64(1))})
	if err != nil || got.Status != "expired" {
		t.Fatalf("past expiry must take precedence at exact quota: %v, %q", err, got.Status)
	}
	got, err = writer.UpdateUser(ctx, user, users.UpdateUserInput{ExpireAt: users.Field[time.Time]{Set: true}})
	if err != nil || got.Status != "limited" {
		t.Fatalf("clearing expiry must reconsider the quota: %v, %q", err, got.Status)
	}
	repeated, err := writer.UpdateUser(ctx, user, users.UpdateUserInput{Status: new("active")})
	if err != nil || repeated.Status != "limited" || len(events) != 5 || events[4].StatusChange != nil ||
		events[4].ReconcileMembership || !slices.Equal(events[4].Changes, []string{"status"}) {
		t.Fatalf("same effective explicit status must emit a generic event only: %v", err)
	}

	missing := uuid.New()
	for _, tc := range []struct {
		id   uuid.UUID
		in   users.UpdateUserInput
		want error
	}{
		{missing, users.UpdateUserInput{CustomRoutingPresetID: field(missing), OutOfRangeField: "telegramId"}, users.ErrMembershipUserNotFound},
		{user, users.UpdateUserInput{CustomRoutingPresetID: field(missing), OutOfRangeField: "telegramId"}, users.ErrUserRoutingPresetNotFound},
		{user, users.UpdateUserInput{OutOfRangeField: "hwidDeviceLimit"}, users.ErrUserUpdateOutOfRange},
		{user, users.UpdateUserInput{TrafficLimitGb: field(int64(1 << 33))}, users.ErrUserUpdateOutOfRange},
		{user, users.UpdateUserInput{Status: new("disabled"), GroupIDs: new([]uuid.UUID{missing})}, users.ErrMembershipSquadNotFound},
		{user, users.UpdateUserInput{Status: new("disabled"), GroupIDs: new([]uuid.UUID{before, before})}, users.ErrMembershipDuplicate},
		{user, users.UpdateUserInput{RoutingPreset: field("ru-split"), CustomRoutingPresetID: field(missing)}, users.ErrUserUpdatePresetConflict},
	} {
		if _, err := writer.UpdateUser(ctx, tc.id, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("wanted %v, got %v", tc.want, err)
		}
	}
	unavailable := users.NewUserWriter(pool, nil, kernel.FixedClock(now))
	if _, err := unavailable.UpdateUser(ctx, user, users.UpdateUserInput{Status: new("disabled")}); !errors.Is(err, users.ErrUserUpdateEffectsMissing) {
		t.Errorf("missing effects port: %v", err)
	}
	unchanged, err := writer.UpdateUser(ctx, user, users.UpdateUserInput{})
	if err != nil || unchanged.Status != "limited" || len(events) != 5 || !slices.Equal(unchanged.GroupIDs, []uuid.UUID{before}) {
		t.Fatalf("a rejected or empty request changed state or added effects: %v", err)
	}
}

func TestUserWriterSerializesWithMembershipWriter(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	user, _, after := seedMembership(t, pool)
	now := time.Date(2026, 12, 3, 9, 20, 30, 0, time.UTC)
	written, release := make(chan struct{}), make(chan struct{})
	old := users.NewMembershipWriter(pool, enqueueMembership(func(context.Context, pgx.Tx, uuid.UUID) error {
		close(written)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	oldDone := make(chan error, 1)
	go func() {
		_, err := old.ReplaceMembership(ctx, user, []uuid.UUID{after})
		oldDone <- err
	}()
	select {
	case <-written:
	case err := <-oldDone:
		t.Fatalf("membership writer did not reach its effects port: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("membership writer did not reach its effects port")
	}

	var events []users.UserUpdateEvent
	writer := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		events = append(events, e)
		return nil
	}), kernel.FixedClock(now))
	in := users.UpdateUserInput{Description: field("metadata")}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_, err := writer.UpdateUser(wait, user, in)
	cancel()
	close(release)
	if oldErr := <-oldDone; oldErr != nil {
		t.Fatal(oldErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || len(events) != 0 {
		t.Fatalf("a concurrent edit bypassed locked membership: %v", err)
	}
	got, err := writer.UpdateUser(ctx, user, in)
	if err != nil || !slices.Equal(got.GroupIDs, []uuid.UUID{after}) || len(events) != 1 || events[0].ReconcileMembership {
		t.Fatalf("metadata edit disturbed committed membership: %v", err)
	}
	priorTimestamp := got.UpdatedAt
	// A different clock makes an unintended scalar write visible.
	later := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		events = append(events, e)
		return nil
	}), kernel.FixedClock(now.Add(time.Minute)))
	got, err = later.UpdateUser(ctx, user, users.UpdateUserInput{GroupIDs: new([]uuid.UUID{})})
	all := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	if err != nil || !slices.Equal(got.GroupIDs, []uuid.UUID{all}) || got.UpdatedAt != priorTimestamp ||
		len(events) != 2 || !events[1].ReconcileMembership || events[1].StatusChange != nil {
		t.Fatalf("membership-only fallback changed scalar timestamp or emitted wrong effects: %v", err)
	}
}

func TestUserWriterReturnsFreshTrafficAndPreservesLegacyFields(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	user, _, _ := seedMembership(t, pool)
	membershipExec(t, pool, `UPDATE users SET enabled_protocols='{"legacy":true}'::jsonb,
		expire_at='2027-01-01T00:00:00.123456Z', telegram_id=9007199254740993 WHERE id=$1`, user)
	membershipExec(t, pool, "INSERT INTO user_traffic (user_id,used_traffic_bytes,lifetime_traffic_bytes) VALUES ($1,1,2)", user)
	now := time.Date(2026, 12, 3, 9, 20, 30, 0, time.UTC)

	writer := users.NewUserWriter(pool, userUpdateEffects(func(ctx context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		// The collector can commit a counter update on a separate connection
		// while the edit holds the user lock and has already resolved status.
		_, err := pool.Exec(ctx, `UPDATE user_traffic SET used_traffic_bytes=$2,lifetime_traffic_bytes=$3,
			online_at=$4 WHERE user_id=$1`, e.UserID, int64(1<<30), int64(2<<30), now)
		return err
	}), kernel.FixedClock(now))
	got, err := writer.UpdateUser(ctx, user, users.UpdateUserInput{
		Status: new("active"), Description: field("metadata"), TrafficLimitGb: field(int64(1)),
	})
	if err != nil || got.Status != "active" || got.TrafficUsedBytes != 1<<30 || got.LifetimeTrafficBytes != 2<<30 ||
		got.LastOnlineAt == nil || *got.LastOnlineAt != "2026-12-03T09:20:30.000Z" {
		t.Fatalf("status must use the edit snapshot and the DTO must show newly committed traffic: %v", err)
	}

	var preserved bool
	err = pool.QueryRow(ctx, `SELECT enabled_protocols='{"legacy":true}'::jsonb
		AND expire_at='2027-01-01T00:00:00.123456Z' AND telegram_id=9007199254740993 FROM users WHERE id=$1`, user).Scan(&preserved)
	if err != nil || !preserved || !slices.Equal(got.EnabledProtocols, []string{"hysteria"}) {
		t.Fatalf("the partial edit changed an omitted legacy field: %v", err)
	}
}
