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

// ResetTraffic and the sweep must serialize on the same user/traffic locks;
// whichever commits first is the only operation allowed to observe the old
// counter and emit the corresponding transition.
func TestLimitSweepRacesResetTraffic(t *testing.T) {
	pool := testPool(t)
	id, _, _ := seedMembership(t, pool)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	membershipExec(t, pool, "UPDATE users SET expire_at=NULL, traffic_limit_bytes=1, status='active' WHERE id=$1", id)
	membershipExec(t, pool, "INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes) VALUES($1,1,1)", id)
	var mu sync.Mutex
	var events []users.UserUpdateEvent
	effects := userUpdateEffects(func(_ context.Context, _ pgx.Tx, e users.UserUpdateEvent) error {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
		return nil
	})
	writer := users.NewUserWriter(pool, effects, kernel.FixedClock(now))
	cs, err := writer.ListLimitCandidates(t.Context(), now)
	if err != nil {
		t.Fatal(err)
	}
	var candidate users.LimitCandidate
	for _, c := range cs {
		if c.ID == id && c.Reason == users.LimitTraffic {
			candidate = c
		}
	}
	if candidate.ID != id {
		t.Fatal("missing candidate")
	}
	start := make(chan struct{})
	finished := make(chan error, 2)
	go func() { <-start; _, e := writer.ApplyLimitCandidate(t.Context(), candidate, now); finished <- e }()
	go func() { <-start; _, e := writer.ResetTraffic(t.Context(), id); finished <- e }()
	close(start)
	for range 2 {
		if e := <-finished; e != nil {
			t.Fatal(e)
		}
	}
	var status string
	var used, lifetime int64
	if err := pool.QueryRow(t.Context(), "SELECT u.status,t.used_traffic_bytes,t.lifetime_traffic_bytes FROM users u JOIN user_traffic t ON t.user_id=u.id WHERE u.id=$1", id).Scan(&status, &used, &lifetime); err != nil {
		t.Fatal(err)
	}
	if status != "active" || used != 0 || lifetime != 1 {
		t.Fatalf("after concurrent reset: %s, used %d, lifetime %d", status, used, lifetime)
	}
	count := map[string]int{}
	for _, e := range events {
		if e.StatusChange != nil {
			count[e.StatusChange.From+"-"+e.StatusChange.To]++
		}
	}
	if count["active-limited"] > 1 || count["active-limited"] != count["limited-active"] {
		t.Fatalf("unexpected transitions %v", count)
	}
}
