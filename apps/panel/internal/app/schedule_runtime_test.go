package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/redis/go-redis/v9"
)

func TestSchedulerIndependentItems(t *testing.T) {
	var calls atomic.Int32
	err := runScheduledItems(t.Context(), []int{1, 2, 3}, func(_ context.Context, x int) error {
		calls.Add(1)
		if x == 1 {
			return errors.New("sensitive agent detail")
		}
		return nil
	})
	if calls.Load() != 3 || err == nil || err.Error() != "1 scheduled items failed" {
		t.Fatal("failure did not remain confined to one item")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = runScheduledItems(ctx, []int{1}, func(context.Context, int) error { t.Error("called after shutdown"); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation lost")
	}
}
func TestSchedulerObservation(t *testing.T) {
	id := uuid.New()
	cumulative := false
	p := fleet.PollStats{Uptime: 12, Cumulative: true, TotalBytesIn: 8, TotalBytesOut: 12, Users: []fleet.PollUserStats{{UserID: id.String(), Protocol: "xray", Engine: "singbox", BytesIn: 2, BytesOut: 4, Cumulative: &cumulative}}, Cores: []fleet.PollCoreTotal{{NoData: true}}}
	start := time.Unix(1700000000, 0)
	end := start.Add(time.Second)
	n := fleet.PollNode{ConsumptionMultiplierTenths: 5}
	s, err := pollSample(n, p, start, end)
	if err != nil || s.Users[0].UserID != id || s.Users[0].Engine != "singbox" || *s.Users[0].Cumulative || s.MultiplierTenths != 5 || s.TotalBytesOut != 12 || !s.Cores[0].NoData || !s.At.Equal(end) {
		t.Fatal("observation changed")
	}
	p.Users[0].UserID = "not-a-user"
	if _, err = pollSample(n, p, start, end); err == nil {
		t.Fatal("invalid identifier admitted")
	}
}
func TestSchedulerLingeringRetention(t *testing.T) {
	m := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: m.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	r := standScheduleRuntime{redis: client, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	id := uuid.New()
	at := time.Unix(1700000000, 123456789)
	key := "node:lingering:" + id.String()
	r.keepLingering(t.Context(), id, nil, at)
	if m.Exists(key) {
		t.Fatal("unknown report created data")
	}
	values := []fleet.PollLingering{{Email: "fixture", Sessions: 2}, {Email: "empty", Sessions: 0}}
	r.keepLingering(t.Context(), id, &values, at)
	got, _ := m.Get(key)
	if got != `{"observedAt":"2023-11-14T22:13:20.123Z","users":[{"email":"fixture","sessions":2}]}` {
		t.Fatal("unexpected cached observation")
	}
	m.FastForward(90 * time.Second)
	if m.Exists(key) {
		t.Fatal("stale report remained")
	}
}
