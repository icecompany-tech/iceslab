package exitrights

import (
	"context"
	"fmt"
	"time"
)

// RunSharedRecovery applies a previously reviewed plan in bounded batches.
// The caller supplies fresh permissions for each batch. No allocator lock
// is held while waiting or loading permissions. Each commit is atomic.
// Cancellation preserves completed moves. Resume with a new preview.
func (a *Allocator) RunSharedRecovery(ctx context.Context, plan SharedRecoveryPlan, batchSize int, interval time.Duration, refresh func(context.Context) ([]Request, error)) (int, error) {
	if batchSize <= 0 || interval <= 0 || refresh == nil {
		return 0, ErrInvalidRequest
	}
	if plan.owner != a {
		return 0, ErrConflict
	}
	done := 0
	for {
		if err := ctx.Err(); err != nil {
			return done, fmt.Errorf("start recovery batch: %w", err)
		}
		// Keep the cooldown across cancellation and approval of a fresh
		// plan. Never hold the allocation lock while waiting or reading ACLs.
		a.mu.Lock()
		delay := time.Until(a.nextRecovery)
		a.mu.Unlock()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return done, fmt.Errorf("wait for recovery batch: %w", ctx.Err())
			case <-timer.C:
			}
		}
		requests, err := refresh(ctx)
		if err != nil {
			return done, err
		}
		n := min(batchSize, len(plan.moves))
		if err := a.commitRecoveryBatch(ctx, &plan, requests, n, interval); err != nil {
			return done, err
		}
		done += n
		if len(plan.moves) == 0 {
			return done, nil
		}
	}
}

func (a *Allocator) commitRecoveryBatch(ctx context.Context, plan *SharedRecoveryPlan, requests []Request, n int, interval time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.validateSharedRecoveryLocked(*plan, requests); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("commit recovery batch: %w", err)
	}
	if time.Now().Before(a.nextRecovery) {
		return ErrConflict
	}
	a.commitSharedMovesLocked(plan.moves[:n])
	if n > 0 {
		a.nextRecovery = time.Now().Add(interval)
	}
	plan.moves = plan.moves[n:]
	plan.grants = plan.grants[n:]
	plan.revision = a.revision
	return nil
}
