package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type greSweepCall struct {
	link     uuid.UUID
	deadline time.Time
	observed error
}

type greSweepWriterStub struct {
	links     []uuid.UUID
	listErr   error
	call      func(context.Context, uuid.UUID) error
	mu        sync.Mutex
	calls     []greSweepCall
	active    int
	maxActive int
}

// The worker deadline covers several serial mTLS and SQL steps. Keep it at
// 10s for real RTTs while leaving most of the 30s traffic lease for fencing.
func TestGRESweepTimingPreservesTrafficLease(t *testing.T) {
	if greSweepLinkTimeout != 10*time.Second {
		t.Fatalf("link timeout = %s, want 10s", greSweepLinkTimeout)
	}
	if greSweepLinkTimeout >= wire.GREProofLifetime {
		t.Fatalf("link timeout = %s, must remain below traffic lease %s", greSweepLinkTimeout, wire.GREProofLifetime)
	}
	if remaining := wire.GREProofLifetime - greSweepLinkTimeout; remaining < 2*time.Second {
		t.Fatalf("traffic lease headroom = %s, want at least 2s", remaining)
	}
}

func (s *greSweepWriterStub) PendingGRELinks(context.Context) ([]uuid.UUID, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return append([]uuid.UUID(nil), s.links...), nil
}

func (s *greSweepWriterStub) RunGRELinkWithProof(ctx context.Context, _ cascades.GREProofPlane, link uuid.UUID) (cascades.GREProgress, error) {
	deadline, _ := ctx.Deadline()
	s.mu.Lock()
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	s.mu.Unlock()
	err := s.call(ctx, link)
	s.mu.Lock()
	s.calls = append(s.calls, greSweepCall{link: link, deadline: deadline, observed: ctx.Err()})
	s.active--
	s.mu.Unlock()
	return cascades.GREProgress{}, err
}

func TestGRESweepIsolatesLinkFailureAndBoundsEachAttempt(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	stub := &greSweepWriterStub{links: []uuid.UUID{first, second}}
	stub.call = func(ctx context.Context, link uuid.UUID) error {
		if link == first {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}

	started := time.Now()
	if err := runGRESweep(context.Background(), stub, nil, nil, time.Second, 10*time.Millisecond); err != nil {
		t.Fatalf("run sweep: %v", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("isolated link exceeded bounded sweep: %s", elapsed)
	}
	stub.mu.Lock()
	calls := append([]greSweepCall(nil), stub.calls...)
	stub.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("processed %d links, want 2", len(stub.calls))
	}
	for i, call := range calls {
		if call.deadline.IsZero() {
			t.Fatalf("call %d has no deadline", i)
		}
	}
	for _, call := range calls {
		if call.link == first && !errors.Is(call.observed, context.DeadlineExceeded) {
			t.Fatalf("first call context = %v, want deadline exceeded", call.observed)
		}
	}
}

func TestGRESweepListFailureRemainsRetryable(t *testing.T) {
	want := errors.New("database unavailable")
	stub := &greSweepWriterStub{listErr: want}

	err := runGRESweep(context.Background(), stub, nil, nil, time.Second, time.Second)
	if !errors.Is(err, want) {
		t.Fatalf("run sweep error = %v, want wrapped list error", err)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("processed %d links after list failure", len(stub.calls))
	}
}

func TestGRESweepStopsOnParentCancellation(t *testing.T) {
	stub := &greSweepWriterStub{links: []uuid.UUID{uuid.New()}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := runGRESweep(ctx, stub, nil, nil, time.Second, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run sweep error = %v, want context canceled", err)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("processed %d links after parent cancellation", len(stub.calls))
	}
}

func TestGRESweepProcessesHealthyLinksAfterUnavailableLinks(t *testing.T) {
	links := make([]uuid.UUID, 0, 9)
	unavailable := make(map[uuid.UUID]bool)
	for i := 0; i < 7; i++ {
		link := uuid.New()
		links = append(links, link)
		unavailable[link] = true
	}
	healthy := []uuid.UUID{uuid.New(), uuid.New()}
	links = append(links, healthy...)
	links = append(links, links[0])
	stub := &greSweepWriterStub{links: links}
	stub.call = func(ctx context.Context, link uuid.UUID) error {
		if unavailable[link] {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}

	if err := runGRESweep(context.Background(), stub, nil, nil, time.Second, 10*time.Millisecond); err != nil {
		t.Fatalf("run sweep: %v", err)
	}
	stub.mu.Lock()
	calls := append([]greSweepCall(nil), stub.calls...)
	maxActive := stub.maxActive
	stub.mu.Unlock()
	if len(calls) != len(links)-1 {
		t.Fatalf("processed %d unique links, want %d", len(calls), len(links)-1)
	}
	seen := make(map[uuid.UUID]bool, len(calls))
	for _, call := range calls {
		seen[call.link] = true
	}
	for _, link := range healthy {
		if !seen[link] {
			t.Fatalf("healthy link %s was not processed", link)
		}
	}
	if maxActive < 2 || maxActive > greSweepConcurrency {
		t.Fatalf("max concurrent links = %d, want between 2 and %d", maxActive, greSweepConcurrency)
	}
}
