package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type standScheduleRuntime struct {
	pool      *pgxpool.Pool
	writers   *operatorWriters
	nodes     *fleet.Nodes
	meter     *statspoll.Writer
	redis     *redis.Client
	logger    *slog.Logger
	mu        sync.Mutex
	state     map[uuid.UUID]*statspoll.State
	statsGate chan struct{}
}

// RunStandScheduler serves only the explicit scheduler role on the stand.
func RunStandScheduler(ctx context.Context, pool *pgxpool.Pool, notify settings.Notifications, logger *slog.Logger, redisURL string) error {
	writers, err := newUserManagementWriter(pool, notify, logger)
	if err != nil {
		return fmt.Errorf("initialize scheduler effects: %w", err)
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return errors.New("invalid scheduler Redis URL")
	}
	cache := redis.NewClient(options)
	defer func() { _ = cache.Close() }()
	r := &standScheduleRuntime{pool: pool, writers: writers, nodes: fleet.NewNodes(pool), meter: statspoll.NewWriter(pool), redis: cache, logger: logger, state: make(map[uuid.UUID]*statspoll.State), statsGate: make(chan struct{}, 1)}
	if err := RunScheduledWorker(ctx, pool, logger, r); err != nil {
		return fmt.Errorf("stand scheduler: %w", err)
	}
	return nil
}

// A failing node does not prevent independent observations from being committed.
func runScheduledItems[T any](ctx context.Context, items []T, perform func(context.Context, T) error) error {
	var next, failed atomic.Int64
	var workers sync.WaitGroup
	for range min(8, len(items)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(items) {
					return
				}
				if err := perform(ctx, items[i]); err != nil {
					failed.Add(1)
				}
			}
		}()
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("scheduler interrupted: %w", err)
	}
	if n := failed.Load(); n > 0 {
		return fmt.Errorf("%d scheduled items failed", n)
	}
	return nil
}

func (r *standScheduleRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	switch name {
	case "reset-traffic-daily", "reset-traffic-monthly-rolling", "reset-traffic-weekly", "reset-traffic-monthly":
		strategy := map[string]string{"reset-traffic-daily": "day", "reset-traffic-monthly-rolling": "rolling", "reset-traffic-weekly": "week", "reset-traffic-monthly": "month"}[name]
		if _, err := r.writers.ResetTrafficForSchedule(ctx, strategy, slot); err != nil {
			return fmt.Errorf("scheduled traffic reset: %w", err)
		}
		return nil
	case "prune-node-minute-traffic", "prune-history":
		return r.runRetention(ctx, name, slot)
	case "review-find-expired", "review-find-exceeded-traffic":
		at := time.Now().UTC()
		list, err := r.writers.ListLimitCandidates(ctx, at)
		if err != nil {
			return fmt.Errorf("list limit candidates: %w", err)
		}
		reason := users.LimitExpired
		if name == "review-find-exceeded-traffic" {
			reason = users.LimitTraffic
		}
		return runScheduledItems(ctx, list, func(ctx context.Context, c users.LimitCandidate) error {
			if c.Reason != reason {
				return nil
			}
			_, err := r.writers.ApplyLimitCandidate(ctx, c, at)
			if err != nil {
				return fmt.Errorf("apply subscriber limit: %w", err)
			}
			return nil
		})
	case "node-metrics-poll":
		return r.enqueueMetrics(ctx)
	case "geo-url-refresh":
		if _, err := geosets.EnqueueDue(ctx, r.pool, slot); err != nil {
			return fmt.Errorf("enqueue due geo sources: %w", err)
		}
		return nil
	case "reconcile-orphan-users":
		if _, err := r.writers.UserWriter.ReconcileOrphanUsers(ctx, slot); err != nil {
			return fmt.Errorf("reconcile orphan users: %w", err)
		}
		return nil
	case "core-release-import":
		return corereleases.New(r.pool).ScanDue(ctx)
	case "node-healthcheck-poll":
		ids, err := r.nodes.PollNodeIDs(ctx)
		if err != nil {
			return fmt.Errorf("list active node IDs: %w", err)
		}
		return enqueueScheduledNodeHealth(ctx, ids)
	case "node-stats-poll":
		select {
		case r.statsGate <- struct{}{}:
			defer func() { <-r.statsGate }()
		case <-ctx.Done():
			return fmt.Errorf("wait for statistics poll: %w", ctx.Err())
		}
		list, err := r.nodes.PollNodes(ctx)
		if err != nil {
			return fmt.Errorf("list scheduled nodes: %w", err)
		}
		live := make(map[uuid.UUID]bool, len(list))
		for _, n := range list {
			live[n.ID] = true
		}
		r.mu.Lock()
		for id := range r.state {
			if !live[id] {
				delete(r.state, id)
			}
		}
		r.mu.Unlock()
		return runScheduledItems(ctx, list, func(ctx context.Context, n fleet.PollNode) error {
			if n.Status == "unreachable" {
				r.breakMinute(n.ID)
				return nil
			}
			return r.pollStats(ctx, n, slot)
		})
	default:
		return errors.New("unknown scheduled operation")
	}
}

// RunNodeHealth reads a new row version at execution, after any queue delay.
func (r *standScheduleRuntime) RunNodeHealth(ctx context.Context, id uuid.UUID) error {
	n, found, err := r.nodes.PollNode(ctx, id)
	if err != nil {
		return fmt.Errorf("read scheduled health target: %w", err)
	}
	if !found {
		return nil
	}
	return r.pollHealth(ctx, n)
}
