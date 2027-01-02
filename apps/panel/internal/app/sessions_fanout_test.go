package app

import (
	"context"
	"sync"
	"testing"
	"time"

	"errors"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

type fanoutAgent struct {
	mu      sync.Mutex
	started map[uuid.UUID]struct{}
	active  int
	peak    int
	barrier chan struct{}
}

func (a *fanoutAgent) LiveSessions(ctx context.Context, id uuid.UUID) (contract.LiveSessions, error) {
	a.mu.Lock()
	a.started[id] = struct{}{}
	a.active++
	if a.active > a.peak {
		a.peak = a.active
	}
	a.mu.Unlock()
	defer func() { a.mu.Lock(); a.active--; a.mu.Unlock() }()
	if a.barrier != nil {
		select {
		case <-a.barrier:
		case <-ctx.Done():
			return contract.LiveSessions{}, ctx.Err()
		}
	}
	return contract.LiveSessions{}, nil
}

func (a *fanoutAgent) RestartSession(context.Context, uuid.UUID, contract.RestartSessionInput) (contract.RestartSessionResult, error) {
	return contract.RestartSessionResult{}, nil
}

func TestSessionFanout(t *testing.T) {
	nodes := make([]sessionNode, 0, 10)
	for i := 0; i < 9; i++ {
		nodes = append(nodes, sessionNode{id: uuid.New(), name: "n", status: "online"})
	}
	nodes = append(nodes, sessionNode{id: uuid.New(), name: "disabled", status: "disabled"})
	agent := &fanoutAgent{started: map[uuid.UUID]struct{}{}, barrier: make(chan struct{})}
	done := make(chan []sessionLiveResult, 1)
	go func() { done <- pollSessionNodes(context.Background(), nodes, agent) }()
	deadline := time.After(2 * time.Second)
	for {
		agent.mu.Lock()
		count, peak := len(agent.started), agent.peak
		agent.mu.Unlock()
		if count == 8 {
			if peak != 8 {
				t.Fatalf("peak=%d", peak)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("fanout did not start eight calls")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	close(agent.barrier)
	select {
	case results := <-done:
		if len(results) != 10 {
			t.Fatalf("results=%d", len(results))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fanout timeout")
	}
	agent.mu.Lock()
	if len(agent.started) != 9 || agent.peak != 8 {
		t.Fatalf("started=%d peak=%d", len(agent.started), agent.peak)
	}
	agent.mu.Unlock()
	for _, n := range nodes {
		if n.status == "disabled" {
			if _, ok := agent.started[n.id]; ok {
				t.Fatal("disabled node was polled")
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	agent = &fanoutAgent{started: map[uuid.UUID]struct{}{}, barrier: make(chan struct{})}
	done = make(chan []sessionLiveResult, 1)
	go func() { done <- pollSessionNodes(ctx, nodes, agent) }()
	deadline = time.After(2 * time.Second)
	for {
		agent.mu.Lock()
		count := len(agent.started)
		agent.mu.Unlock()
		if count == 8 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("cancel case did not start eight calls")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	close(agent.barrier)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel fanout timeout")
	}
	if _, ok := agent.started[nodes[8].id]; ok {
		t.Fatal("ninth node was polled after cancellation")
	}
}

func TestSessionFanoutNilAgentWithLiveContext(t *testing.T) {
	results := pollSessionNodes(context.Background(), []sessionNode{{id: uuid.New(), status: "online"}}, nil)
	if len(results) != 1 || !errors.Is(results[0].err, contract.ErrAgentUnavailable) {
		t.Fatalf("unexpected results: %+v", results)
	}
}

func TestSessionFanoutPreCancelledDoesNotCallNilAgent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	nodes := []sessionNode{{id: uuid.New(), status: "online"}}
	agent := &fanoutAgent{started: map[uuid.UUID]struct{}{}}
	results := pollSessionNodes(ctx, nodes, agent)
	if len(results) != 1 || !errors.Is(results[0].err, context.Canceled) || len(agent.started) != 0 {
		t.Fatalf("expected cancellation result: %+v", results)
	}
}
