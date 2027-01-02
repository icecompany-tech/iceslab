package users_test

import (
	"context"
	"errors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestObservationDisableRetryAndNearLimits(t *testing.T) {
	pool := testPool(t)
	ctx := t.Context()
	id, _, _ := seedMembership(t, pool)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	membershipExec(t, pool, "UPDATE users SET status='active',traffic_limit_bytes=100,expire_at=$2 WHERE id=$1", id, now.AddDate(0, 0, users.NearExpiryDays))
	membershipExec(t, pool, "INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes) VALUES($1,90,90)", id)
	var name string
	if err := pool.QueryRow(ctx, "SELECT username FROM users WHERE id=$1", id).Scan(&name); err != nil {
		t.Fatal(err)
	}
	calls := 0
	fail := errors.New("synthetic event failure")
	writer := users.NewUserWriter(pool, userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		calls++
		if e.UserID != id || !e.ReconcileMembership || e.StatusChange == nil || e.StatusChange.From != "active" || e.StatusChange.To != "disabled" {
			t.Fatal("wrong observation effect")
		}
		if calls == 1 {
			return fail
		}
		return nil
	}), kernel.FixedClock(now))
	check := func(want bool) {
		t.Helper()
		expiring, near, err := writer.ListNearLimits(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		var byDate, byUsage bool
		for _, row := range expiring {
			if row.Username == name {
				byDate = true
			}
		}
		for _, row := range near {
			if row.Username == name {
				byUsage = true
				if row.Percent != 90 {
					t.Fatal("wrong quota percentage")
				}
			}
		}
		if byDate != want || byUsage != want {
			t.Fatalf("date=%v quota=%v want=%v", byDate, byUsage, want)
		}
	}
	check(true)
	disable := func() (bool, error) {
		var changed bool
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var e error
			changed, e = writer.ApplyObservationDisable(ctx, tx, id)
			return e
		})
		return changed, err
	}
	if _, err := disable(); !errors.Is(err, fail) {
		t.Fatalf("expected rollback: %v", err)
	}
	check(true)
	if ok, err := disable(); !ok || err != nil {
		t.Fatalf("retry: %v", err)
	}
	check(false)
	if ok, err := disable(); ok || err != nil || calls != 2 {
		t.Fatalf("duplicate effect: %v calls=%d", err, calls)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ApplyObservationDisable(ctx, tx, id); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatalf("masked transaction failure: %v", err)
	}
}
