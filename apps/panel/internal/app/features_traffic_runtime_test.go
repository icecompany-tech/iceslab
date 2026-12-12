package app

import (
	"context"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
)

func newFeatureMeter(pool *pgxpool.Pool, writers *operatorWriters, cache *redis.Client, logger *slog.Logger) *standScheduleRuntime {
	return &standScheduleRuntime{pool: pool, writers: writers, nodes: contract.NewNodes(pool), meter: statspoll.NewWriter(pool), redis: cache, logger: logger, state: make(map[uuid.UUID]*statspoll.State), statsGate: make(chan struct{}, 1), coreInst: coreinstall.NewStore(pool)}
}

func startFeatureTraffic(t *testing.T, ctx context.Context, pool *pgxpool.Pool, writers *operatorWriters, logger *slog.Logger) {
	t.Helper()
	redisServer := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	r := newFeatureMeter(pool, writers, cache, logger)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case slot := <-ticker.C:
				// Let the initial membership job finish before simulating usage.
				// The inbound roster can admit a user before this receipt exists.
				var ready bool
				if err := pool.QueryRow(runCtx, `SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node' AND state='completed' AND metadata->'output'->>'state'='acknowledged' AND metadata->'output'->>'action'='add')`).Scan(&ready); err != nil {
					if runCtx.Err() == nil {
						t.Error("read initial membership receipt")
					}
					return
				}
				if !ready {
					continue
				}
				nodes, err := r.nodes.PollNodes(runCtx)
				if err != nil {
					continue
				}
				for _, n := range nodes {
					host, _, err := net.SplitHostPort(n.Address)
					if err != nil || host != "127.0.0.1" {
						continue
					}
					if err := r.pollStats(runCtx, n, slot.UTC()); err != nil {
						continue
					}
				}
				_ = r.Run(runCtx, "review-find-exceeded-traffic", slot.UTC())
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("traffic runtime did not stop")
		}
		_ = cache.Close()
	})
}
