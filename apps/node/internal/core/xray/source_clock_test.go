package xray

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// Reconstructing a Unix millisecond from two time.Now samples can put the
// second monotonic instant slightly earlier. An unchanged drawing must retain
// its process and enforce the earlier bound rather than drop unrelated streams.
func TestSourceProcessClockEarlierBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		current := now.Add(time.Second + 500*time.Microsecond)
		ctx, clock := newSourceProcessClock(t.Context(), current)
		defer clock.stop()
		next := current.Add(-time.Microsecond)
		if next.UnixMilli() != current.UnixMilli() || !clock.renew(current, next) || clock.deadline != next || ctx.Err() != nil {
			t.Fatal("a tighter monotonic bound for the same expiry forced a process restart")
		}
		if clock.renew(current, current.Add(time.Hour)) || clock.renew(next, time.Time{}) || clock.renew(next, now) {
			t.Fatal("accepted a stale clock or expired bound")
		}
		shorter := time.Now().Add(80 * time.Millisecond)
		if !clock.renew(next, shorter) {
			t.Fatal("refused an earlier live deadline")
		}
		select {
		case <-ctx.Done():
			if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) || time.Now().Before(shorter) || clock.renew(shorter, current) {
				t.Fatal("early, wrong or reversible expiry")
			}
		case <-time.After(750 * time.Millisecond):
			t.Fatal("deadline change did not constrain the running process")
		}
	})
}
