package users_test

import (
	"context"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
)

func TestScheduledTrafficSwitchToRollingWaitsFromLateCalendarReset(t *testing.T) {
	pool, queue := scheduledFixture(t)
	slot := time.Date(2027, 4, 1, 0, 5, 0, 0, time.UTC)
	calendarAppliedAt := slot.Add(48*time.Hour + 5*time.Minute)
	const rollingPeriod = 720 * time.Hour
	id := makeResetSubscriber(t, pool, "day", "active", slot)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `DELETE FROM panel.river_job
			WHERE kind='traffic_reset_fixture' AND args->>'user_id'=$1`, id.String()); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM panel.traffic_calendar_reset_times
			WHERE user_hash=sha256(uuid_send($1::uuid))`, id); err != nil {
			t.Error(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM panel.traffic_reset_windows
			WHERE strategy IN ('day','rolling')`); err != nil {
			t.Error(err)
		}
	})

	effects := userUpdateEffects(func(ctx context.Context, tx pgx.Tx, e users.UserUpdateEvent) error {
		_, err := queue.InsertTx(ctx, tx, trafficResetJob{UserID: e.UserID, PreviousBytes: *e.TrafficResetPreviousBytes}, nil)
		return err
	})
	run := func(strategy string, slot, execution time.Time, want int) {
		t.Helper()
		writer := users.NewUserWriter(pool, effects, kernel.FixedClock(execution))
		if n, err := writer.ResetTrafficForSchedule(t.Context(), strategy, slot); err != nil || n != want {
			t.Fatalf("%s slot %s at %s reset %d subscribers, want %d (err=%v)", strategy, slot, execution, n, want, err)
		}
	}
	add := func(bytes int64) {
		t.Helper()
		if err := addFixtureTraffic(t.Context(), pool, id, bytes); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantUsed, wantLifetime int64, wantEvents int) {
		t.Helper()
		var used, lifetime int64
		var events int
		if err := pool.QueryRow(t.Context(), `SELECT used_traffic_bytes, lifetime_traffic_bytes,
			(SELECT count(*) FROM panel.river_job WHERE kind='traffic_reset_fixture' AND args->>'user_id'=$1::text)
			FROM user_traffic WHERE user_id=$1::text::uuid`, id.String()).Scan(&used, &lifetime, &events); err != nil {
			t.Fatal(err)
		}
		if used != wantUsed || lifetime != wantLifetime || events != wantEvents {
			t.Fatalf("usage=%d lifetime=%d effects=%d, want %d/%d/%d", used, lifetime, events, wantUsed, wantLifetime, wantEvents)
		}
	}
	checkCalendarTime := func(want bool) {
		t.Helper()
		var present bool
		if err := pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM panel.traffic_calendar_reset_times
			WHERE user_hash=sha256(uuid_send($1::uuid)) AND applied_at=$2)`, id, calendarAppliedAt).Scan(&present); err != nil || present != want {
			t.Fatalf("calendar execution time present=%t, want %t (err=%v)", present, want, err)
		}
	}

	add(97)
	run("day", slot, calendarAppliedAt, 1)
	check(0, 97, 1)
	add(41)
	run("day", slot, calendarAppliedAt.Add(time.Minute), 0)
	check(41, 138, 1)
	membershipExec(t, pool, `UPDATE users SET traffic_limit_strategy='rolling' WHERE id=$1`, id)

	// The first rolling slot is past the limit measured from the original
	// calendar slot but still almost two days early relative to the reset.
	early := slot.Add(rollingPeriod + 5*time.Minute)
	run("rolling", early, early, 0)
	check(41, 138, 1)
	boundary := calendarAppliedAt.Add(rollingPeriod)
	run("rolling", boundary, boundary, 0)
	check(41, 138, 1)
	checkCalendarTime(true)
	due := boundary.Add(24 * time.Hour)
	run("rolling", due, due, 1)
	check(0, 138, 2)
	checkCalendarTime(false)
	add(13)
	run("rolling", due, due.Add(time.Minute), 0)
	check(13, 151, 2)
}
