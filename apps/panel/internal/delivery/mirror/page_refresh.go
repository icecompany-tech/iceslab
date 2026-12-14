package mirror

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// PrepareSubscription covers the race between receiving a new link and installing its
// snapshot. A miss can only wait for local updates, never trigger a database read.
func (m *Mirror) PrepareSubscription(ctx context.Context, token string, req ClientRequest) (Prepared, error) {
	var deadline <-chan time.Time
	for {
		// Subscribe before lookup so an install between lookup and wait is visible.
		m.mu.RLock()
		next := m.installed
		m.mu.RUnlock()
		p, err := m.Prepare(token, req)
		var refusal *kernel.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "NOT_FOUND" {
			return p, err
		}
		if deadline == nil {
			select {
			case m.subscriptionWaiters <- struct{}{}:
				defer func() { <-m.subscriptionWaiters }()
			default:
				return p, err
			}
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			deadline = timer.C
		}
		select {
		case <-ctx.Done():
			return Prepared{}, fmt.Errorf("wait for subscription: %w", ctx.Err())
		case <-deadline:
			return p, err
		case <-next:
		}
	}
}
