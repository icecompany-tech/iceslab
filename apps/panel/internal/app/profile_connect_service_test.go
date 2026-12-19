package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

type profileConnectProjectionFake struct {
	projection ProfileConnectProjection
	err        error
	called     *int
}

func (f profileConnectProjectionFake) Projection(context.Context, uuid.UUID) (ProfileConnectProjection, error) {
	if f.called != nil {
		*f.called++
	}
	return f.projection, f.err
}

type profileConnectProbeFake struct {
	mu         sync.Mutex
	seen       []string
	errAt      string
	failure    error
	secret     string
	started    chan struct{}
	complete   chan struct{}
	active     atomic.Int32
	max        atomic.Int32
	noDeadline atomic.Int32
}

func (f *profileConnectProbeFake) Probe(ctx context.Context, target ProfileConnectTarget) (ProfileConnectResult, error) {
	active := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		max := f.max.Load()
		if active <= max || f.max.CompareAndSwap(max, active) {
			break
		}
	}
	if _, ok := ctx.Deadline(); !ok {
		f.noDeadline.Add(1)
	}
	if f.started != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
	}
	if f.complete != nil {
		select {
		case <-f.complete:
		case <-ctx.Done():
			return ProfileConnectResult{}, ctx.Err()
		}
	}
	f.mu.Lock()
	f.seen = append(f.seen, target.HostRemark)
	f.mu.Unlock()
	if target.HostRemark == f.errAt {
		if f.failure != nil {
			return ProfileConnectResult{}, f.failure
		}
		return ProfileConnectResult{}, errors.New(f.secret)
	}
	latency := 17
	wrong := "wrong"
	return ProfileConnectResult{BindingID: wrong, HostID: &wrong, HostRemark: wrong, Protocol: wrong, NodeName: wrong, Endpoint: wrong, Port: 1, Probe: "skip", Kind: wrong, SNI: &wrong, LatencyMS: &latency, OK: true}, nil
}

func connectTargets(names ...string) []ProfileConnectTarget {
	out := make([]ProfileConnectTarget, 0, len(names))
	for _, name := range names {
		out = append(out, ProfileConnectTarget{BindingID: uuid.New(), HostRemark: name, Endpoint: name + ".example", Port: 443, Protocol: "xray", NodeName: "node"})
	}
	return out
}

func TestProfileConnectServicePreservesOrderAndEmpty(t *testing.T) {
	projection := ProfileConnectProjection{Targets: connectTargets("first", "second", "third")}
	probe := &profileConnectProbeFake{}
	got, err := newProfileConnectService(profileConnectProjectionFake{projection: projection}, probe).TestConnect(context.Background(), uuid.New())
	if err != nil || len(got) != 3 {
		t.Fatalf("results=%#v err=%v", got, err)
	}
	for i, want := range []string{"first", "second", "third"} {
		if got[i].HostRemark != want {
			t.Fatalf("result order=%#v", got)
		}
	}
	empty, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{}}, probe).TestConnect(context.Background(), uuid.New())
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty=%#v err=%v", empty, err)
	}
}

func TestProfileConnectServiceReturnsSafeFailureForOneProbe(t *testing.T) {
	probe := &profileConnectProbeFake{errAt: "bad", secret: "dial credential secret"}
	got, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{Targets: connectTargets("ok", "bad")}}, probe).TestConnect(context.Background(), uuid.New())
	if err != nil || len(got) != 2 || got[0].OK != true || got[1].OK || got[1].Error == nil || *got[1].Error != "probe failed" {
		t.Fatalf("results=%#v err=%v", got, err)
	}
	if got[1].HostRemark != "bad" || errors.Is(err, errors.New("dial credential secret")) {
		t.Fatalf("unsafe failure=%#v err=%v", got, err)
	}
}

func TestProfileConnectServiceDistinguishesAllowlistRefusal(t *testing.T) {
	probe := &profileConnectProbeFake{errAt: "blocked", failure: ErrProfileConnectEndpointNotApproved}
	got, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{Targets: connectTargets("blocked")}}, probe).TestConnect(context.Background(), uuid.New())
	if err != nil || len(got) != 1 || got[0].OK || got[0].Error == nil || *got[0].Error != "endpoint not approved" {
		t.Fatalf("results=%#v err=%v", got, err)
	}
}

func TestProfileConnectServiceHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	probe := &profileConnectProbeFake{started: make(chan struct{}, 1), complete: make(chan struct{})}
	_, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{Targets: connectTargets("one")}}, probe).TestConnect(ctx, uuid.New())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v", err)
	}
	if probe.noDeadline.Load() != 0 {
		t.Fatal("probe context had no per-target deadline")
	}
}

func TestProfileConnectServiceChecksPreCancellation(t *testing.T) {
	called := 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newProfileConnectService(profileConnectProjectionFake{called: &called}, &profileConnectProbeFake{}).TestConnect(ctx, uuid.New())
	if !errors.Is(err, context.Canceled) || called != 0 {
		t.Fatalf("err=%v projectionCalls=%d", err, called)
	}
}

func TestProfileConnectServiceCapsFanoutAtEight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe := &profileConnectProbeFake{started: make(chan struct{}, 9), complete: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{Targets: connectTargets("1", "2", "3", "4", "5", "6", "7", "8", "9")}}, probe).TestConnect(ctx, uuid.New())
		done <- err
	}()
	for range 8 {
		select {
		case <-probe.started:
		case <-time.After(time.Second):
			t.Fatal("worker did not start")
		}
	}
	if got := probe.max.Load(); got > profileConnectWorkers {
		t.Fatalf("max active=%d", got)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
}

func TestProfileConnectServicePutsDestFirstAndMergesMetadata(t *testing.T) {
	probe := &profileConnectProbeFake{}
	projection := ProfileConnectProjection{Protocol: "xray", RealityDest: "cdn.example:443", RealityServerNames: []string{"sni.example"}, Targets: connectTargets("endpoint")}
	got, err := newProfileConnectService(profileConnectProjectionFake{projection: projection}, probe).TestConnect(context.Background(), uuid.New())
	if err != nil || len(got) != 2 {
		t.Fatalf("results=%#v err=%v", got, err)
	}
	if got[0].Kind != "dest" || got[0].BindingID != "reality-dest" || got[0].HostID != nil || got[0].Endpoint != "cdn.example" || got[0].Port != 443 || got[0].SNI == nil || *got[0].SNI != "sni.example" || got[0].LatencyMS == nil || *got[0].LatencyMS != 17 {
		t.Fatalf("dest=%#v", got[0])
	}
	if got[1].Kind != "endpoint" || got[1].HostRemark != "endpoint" {
		t.Fatalf("endpoint=%#v", got[1])
	}
}
