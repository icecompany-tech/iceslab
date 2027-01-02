package journal

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestQueueRunRejectsConcurrentRunAndRestartsAfterJoin(t *testing.T) {
	q := NewQueue(1)
	client := &http.Client{}
	endpoint := "https://127.0.0.1:1" + Path

	start := func(ctx context.Context) <-chan error {
		done := make(chan error, 1)
		go func() { done <- q.Run(ctx, client, endpoint) }()
		deadline := time.Now().Add(time.Second)
		for {
			q.mu.Lock()
			running := q.running
			q.mu.Unlock()
			if running {
				return done
			}
			if time.Now().After(deadline) {
				t.Fatal("journal sender did not enter running state")
			}
			time.Sleep(time.Millisecond)
		}
	}

	firstCtx, cancelFirst := context.WithCancel(t.Context())
	firstDone := start(firstCtx)
	probe, cancelProbe := context.WithTimeout(t.Context(), time.Second)
	defer cancelProbe()
	if err := q.Run(probe, client, endpoint); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("concurrent Run error=%v, want already running", err)
	}
	cancelFirst()
	if err := <-firstDone; err != nil {
		t.Fatalf("first Run after cancel: %v", err)
	}

	secondCtx, cancelSecond := context.WithCancel(t.Context())
	secondDone := start(secondCtx)
	cancelSecond()
	if err := <-secondDone; err != nil {
		t.Fatalf("restart Run after join: %v", err)
	}
}
