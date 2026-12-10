package snapshot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestReadProofExcludesAlreadyStartedReadAndSharesNextRead(t *testing.T) {
	ctx := context.Background()
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	pub := NewPublisher(func(context.Context) (Snapshot, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
			return Snapshot{Users: []contract.UserRecord{{ID: "old"}}}, nil
		}
		return Snapshot{}, nil
	}, kernel.FixedClock(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)))
	done := make(chan error, 1)
	go func() {
		_, err := pub.Rebuild(ctx)
		done <- err
	}()
	<-started
	barrier := pub.started.Load()
	waitCtx, cancel := context.WithCancel(ctx)
	waiter := make(chan error, 1)
	go func() {
		_, _, err := pub.readAfter(waitCtx, barrier)
		waiter <- err
	}()
	cancel()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			close(release)
			t.Fatal("cancelled poll:", err)
		}
	case <-time.After(time.Second):
		close(release)
		t.Fatal("cancelled poll waited for another source read")
	}
	close(release)
	if err := <-done; err != nil || pub.Current().Users != 1 {
		t.Fatal("could not establish previous read", err)
	}
	for i := 0; i < 2; i++ {
		built, _, err := pub.readAfter(ctx, barrier)
		if err != nil || built.Users != 0 || calls.Load() != 2 {
			t.Fatal("confirmation did not reuse a later complete source read", calls.Load(), err)
		}
	}
}
