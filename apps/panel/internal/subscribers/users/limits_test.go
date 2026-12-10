package users_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
)

func TestLimitSweepCandidatesAndZeroWithoutTraffic(t *testing.T) {
	pool := testPool(t)
	id, _, _ := seedMembership(t, pool)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	membershipExec(t, pool, "UPDATE users SET expire_at=$2, traffic_limit_bytes=0, status='active' WHERE id=$1", id, now.Add(-time.Minute))
	got, err := users.NewUserWriter(pool, nil, kernel.FixedClock(now)).ListLimitCandidates(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Reason != users.LimitExpired {
		t.Fatalf("want only expiry without traffic row, got %#v", got)
	}
}

func TestLimitSweepZeroWithTraffic(t *testing.T) {
	pool := testPool(t)
	id, _, _ := seedMembership(t, pool)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	membershipExec(t, pool, "UPDATE users SET expire_at=NULL, traffic_limit_bytes=0, status='active' WHERE id=$1", id)
	membershipExec(t, pool, "INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes) VALUES($1,0,0)", id)
	var mu sync.Mutex
	var events []users.UserUpdateEvent
	effects := userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
		return nil
	})
	w := users.NewUserWriter(pool, effects, kernel.FixedClock(now))
	candidates, err := w.ListLimitCandidates(context.Background(), now)
	if err != nil || len(candidates) != 1 || candidates[0].Reason != users.LimitTraffic {
		t.Fatalf("candidate: %v %#v", err, candidates)
	}
	changed, err := w.ApplyLimitCandidate(context.Background(), candidates[0], now)
	if err != nil || !changed {
		t.Fatalf("apply: %v %v", changed, err)
	}
	if len(events) != 1 || len(events[0].Changes) != 0 || !events[0].ReconcileMembership || events[0].StatusChange == nil || events[0].StatusChange.To != "limited" {
		t.Fatalf("events: %#v", events)
	}
}
