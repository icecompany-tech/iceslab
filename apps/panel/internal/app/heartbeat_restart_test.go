package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

func TestTrackHeartbeatRestartMarkerAndRollback(t *testing.T) {
	mini := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = cache.Close() })
	id := uuid.New()
	var calls int
	enqueue := func(context.Context) error { calls++; return nil }
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-a", enqueue); err != nil || calls != 0 {
		t.Fatalf("first marker: err=%v calls=%d", err, calls)
	}
	key := "node:" + id.String() + ":agentStartTime"
	if got, _ := mini.Get(key); got != "boot-a" || mini.TTL(key) <= 6*24*time.Hour {
		t.Fatal("first marker or seven-day TTL missing")
	}
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-a", enqueue); err != nil || calls != 0 {
		t.Fatalf("same marker: err=%v calls=%d", err, calls)
	}
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-b", enqueue); err != nil || calls != 1 {
		got, _ := mini.Get(key)
		t.Fatalf("changed marker: err=%v calls=%d value=%q", err, calls, got)
	}
	if got, _ := mini.Get(key); got != "boot-b" {
		t.Fatal("changed marker was not retained")
	}
}

func TestTrackHeartbeatRestartFailureRollsBackForRetry(t *testing.T) {
	mini := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = cache.Close() })
	id := uuid.New()
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-a", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	fail := errors.New("synthetic enqueue failure")
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-b", func(context.Context) error { return fail }); err == nil || !strings.Contains(err.Error(), "enqueue heartbeat restart") {
		t.Fatal("enqueue failure was not returned")
	}
	key := "node:" + id.String() + ":agentStartTime"
	if got, _ := mini.Get(key); got != "boot-a" {
		t.Fatal("failed enqueue did not restore previous marker")
	}
	var calls int
	if err := trackHeartbeatRestart(t.Context(), cache, id, "boot-b", func(context.Context) error { calls++; return nil }); err != nil || calls != 1 {
		t.Fatal("retry did not enqueue after rollback")
	}
	if got, _ := mini.Get(key); got != "boot-b" {
		t.Fatal("retry marker was not retained")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := trackHeartbeatRestart(ctx, cache, id, "boot-c", func(context.Context) error {
		cancel()
		return fail
	}); err == nil {
		t.Fatal("cancelled enqueue failure was not returned")
	}
	if got, _ := mini.Get(key); got != "boot-b" {
		t.Fatalf("cancelled enqueue did not restore previous marker: %q", got)
	}
}

func TestTrackHeartbeatRestartValidatesMarker(t *testing.T) {
	mini := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = cache.Close() })
	for _, marker := range []string{"", strings.Repeat("a", 65), "boot space", "boot/ slash", "кириллица"} {
		if err := trackHeartbeatRestart(t.Context(), cache, uuid.New(), marker, func(context.Context) error { t.Fatal("invalid marker enqueued"); return nil }); !errors.Is(err, errHeartbeatStartInput) {
			t.Fatalf("marker %q accepted: %v", marker, err)
		}
	}
}
