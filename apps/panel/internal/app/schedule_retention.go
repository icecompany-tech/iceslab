package app

import (
	"context"
	"fmt"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"time"
)

func (r *standScheduleRuntime) runRetention(ctx context.Context, name string, slot time.Time) error {
	// The original slot fixes the cutoffs for a retry; all predicates are strict.
	if name == "prune-node-minute-traffic" {
		if _, err := metering.PruneMinuteTraffic(ctx, r.pool, slot); err != nil {
			return fmt.Errorf("prune minute traffic: %w", err)
		}
		if err := statspoll.NewWriter(r.pool).PruneCounters(ctx); err != nil {
			return fmt.Errorf("prune node counters: %w", err)
		}
		return nil
	}
	steps := []func(context.Context) error{
		func(c context.Context) error {
			_, e := metering.PruneNodeUserUsage(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneNodeUserUsage: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := metering.PruneNodeUsage(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneNodeUsage: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := delivery.PruneSubscriptionRequests(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneSubscriptionRequests: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := delivery.PruneSubscriptionEvents(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneSubscriptionEvents: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := fleet.PruneBootstrapTokens(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneBootstrapTokens: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := subscribers.PruneHWIDDevices(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneHWIDDevices: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := journal.PruneAdminAudit(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneAdminAudit: %w", e)
			}
			return nil
		},
		func(c context.Context) error {
			_, e := subscribers.PruneDeletedUsers(c, r.pool, slot)
			if e != nil {
				return fmt.Errorf("PruneDeletedUsers: %w", e)
			}
			return nil
		},
	}
	return runScheduledItems(ctx, steps, func(c context.Context, step func(context.Context) error) error { return step(c) })
}
