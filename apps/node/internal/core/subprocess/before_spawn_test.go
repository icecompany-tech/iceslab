package subprocess

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestBeforeSpawnRejectsStart(t *testing.T) {
	denied := errors.New("spawn refused by fixture")
	proc := New(Config{
		Name: "refused-fixture", Binary: "missing-test-binary", Logger: newSilentLogger(),
		BeforeSpawn: func(context.Context) error { return denied },
	})
	if err := proc.Start(t.Context()); !errors.Is(err, denied) || proc.PID() != 0 {
		t.Fatal("the initial spawn did not honor the guard")
	}
}

func TestBeforeSpawnRechecksAfterBackoff(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("cannot find the test fixture executable")
	}
	var revoked atomic.Bool
	var attempts atomic.Int32
	blocked := make(chan struct{})
	proc := New(Config{
		Name: "respawn-fixture", Binary: binary, Args: []string{"-test.run=^$"}, Logger: newSilentLogger(),
		MaxRestarts: 3, RestartBackoff: 10 * time.Millisecond,
		OnRestart: func(RestartEvent) { revoked.Store(true) },
		BeforeSpawn: func(context.Context) error {
			attempts.Add(1)
			if revoked.Load() {
				close(blocked)
				return errors.New("spawn refused during backoff")
			}
			return nil
		},
	})
	if err := proc.Start(t.Context()); err != nil {
		t.Fatal("the first synthetic child failed to start")
	}
	t.Cleanup(func() { _ = proc.Stop(context.Background()) })
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor did not call the guard on respawn")
	}
	if proc.PID() != 0 || attempts.Load() != 2 {
		t.Fatal("the denied supervisor retry started or retried again")
	}
}
