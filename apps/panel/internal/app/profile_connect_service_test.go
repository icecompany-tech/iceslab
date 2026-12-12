package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

type profileConnectProjectionFake struct {
	projection ProfileConnectProjection
	err        error
}

func (f profileConnectProjectionFake) Projection(context.Context, uuid.UUID) (ProfileConnectProjection, error) {
	return f.projection, f.err
}

type profileConnectProbeFake struct {
	mu       sync.Mutex
	seen     []string
	errAt    string
	secret   string
	started  chan struct{}
	complete chan struct{}
}

func (f *profileConnectProbeFake) Probe(ctx context.Context, target ProfileConnectTarget) (ProfileConnectResult, error) {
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
		return ProfileConnectResult{}, errors.New(f.secret)
	}
	return ProfileConnectResult{BindingID: target.BindingID.String(), HostRemark: target.HostRemark, Endpoint: target.Endpoint, Port: int(target.Port), Protocol: target.Protocol, NodeName: target.NodeName, Probe: "tcp", Kind: "endpoint", OK: true}, nil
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

func TestProfileConnectServiceHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	probe := &profileConnectProbeFake{started: make(chan struct{}, 1), complete: make(chan struct{})}
	_, err := newProfileConnectService(profileConnectProjectionFake{projection: ProfileConnectProjection{Targets: connectTargets("one")}}, probe).TestConnect(ctx, uuid.New())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error=%v", err)
	}
}
