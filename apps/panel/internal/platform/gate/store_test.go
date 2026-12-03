package gate_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
)

func newStore(t *testing.T) (*gate.Store, *miniredis.Miniredis) {
	t.Helper()
	m := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	return gate.NewStore(client), m
}

func TestBanKeyAndFirstHit(t *testing.T) {
	s, m := newStore(t)
	ctx := context.Background()
	first, err := s.Ban(ctx, "203.0.113.9", time.Hour)
	if err != nil || !first {
		t.Fatalf("first = %v, err = %v", first, err)
	}
	// The old backend's key, read by both sides.
	if !m.Exists("sec:blacklist:203.0.113.9") {
		t.Fatal(m.Keys())
	}
	if ttl := m.TTL("sec:blacklist:203.0.113.9"); ttl != time.Hour {
		t.Fatalf("ttl = %v", ttl)
	}
	again, err := s.Ban(ctx, "203.0.113.9", time.Hour)
	if err != nil || again {
		t.Fatalf("second hit: first = %v, err = %v", again, err)
	}
	banned, err := s.Banned(ctx, "203.0.113.9")
	if err != nil || !banned {
		t.Fatalf("banned = %v, err = %v", banned, err)
	}
	if banned, err := s.Banned(ctx, "203.0.113.10"); err != nil || banned {
		t.Fatalf("banned = %v, err = %v", banned, err)
	}
}

func TestTheLimitCountsInThePluginsKey(t *testing.T) {
	s, m := newStore(t)
	ctx := context.Background()
	for i := 1; i <= 100; i++ {
		v, err := s.CountRequest(ctx, "203.0.113.9")
		if err != nil {
			t.Fatal(err)
		}
		if !v.Allowed || v.Remaining != 100-i {
			t.Fatalf("request %d: %+v", i, v)
		}
	}
	v, err := s.CountRequest(ctx, "203.0.113.9")
	if err != nil {
		t.Fatal(err)
	}
	if v.Allowed || v.Remaining != 0 {
		t.Fatalf("over budget: %+v", v)
	}
	if !m.Exists("fastify-rate-limit-203.0.113.9") {
		t.Fatal(m.Keys())
	}
	if ttl := m.TTL("fastify-rate-limit-203.0.113.9"); ttl <= 0 || ttl > time.Minute {
		t.Fatalf("ttl = %v", ttl)
	}
}

func TestRedisAwayIsAnError(t *testing.T) {
	s, m := newStore(t)
	m.Close()
	ctx := context.Background()
	if _, err := s.Banned(ctx, "x"); err == nil {
		t.Error("Banned")
	}
	if _, err := s.Ban(ctx, "x", time.Hour); err == nil {
		t.Error("Ban")
	}
	if _, err := s.CountRequest(ctx, "x"); err == nil {
		t.Error("CountRequest")
	}
}
