//go:build linux

package xray

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

// TestSourceGateStopSerializesAndRetainsPort uses a deliberately held local
// child.  stopBeforeSourcePublish must keep the old relay listener owned by
// sourceGates until that child has been reaped; Adapter.Stop must serialize
// behind it and then close the drawing.  The marker/FIFO pair is the
// synchronization primitive: no sleep is used as evidence of either state.
func TestSourceGateStopSerializesAndRetainsPort(t *testing.T) {
	dir := t.TempDir()
	ready, term, hold, release := filepath.Join(dir, "ready"), filepath.Join(dir, "term"), filepath.Join(dir, "hold"), filepath.Join(dir, "release")
	if err := syscall.Mkfifo(hold, 0o600); err != nil {
		t.Fatalf("mkfifo hold: %v", err)
	}
	if err := syscall.Mkfifo(release, 0o600); err != nil {
		t.Fatalf("mkfifo release: %v", err)
	}
	holdRW, err := os.OpenFile(hold, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open hold fifo: %v", err)
	}
	releaseRW, err := os.OpenFile(release, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		_ = holdRW.Close()
		t.Fatalf("open release fifo: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fixture := subprocess.New(subprocess.Config{
		Name:   "source-gate-stop-fixture",
		Binary: "/bin/sh",
		Args: []string{"-c", "trap 'exec 3<\"$RELEASE_FIFO\"; printf term > \"$STOP_MARKER\"; cat <&3 >/dev/null; exit 0' TERM; printf ready > \"$READY_MARKER\"; cat \"$HOLD_FIFO\" >/dev/null"},
		Env: []string{
			"READY_MARKER=" + ready,
			"STOP_MARKER=" + term,
			"HOLD_FIFO=" + hold,
			"RELEASE_FIFO=" + release,
		},
		Logger: logger,
	})
	if err := fixture.Start(context.Background()); err != nil {
		_ = releaseRW.Close()
		_ = holdRW.Close()
		t.Fatalf("start local fixture: %v", err)
	}
	t.Cleanup(func() {
		_ = releaseRW.Close()
		_ = holdRW.Close()
		_ = fixture.Stop(context.Background())
	})
	waitSourceGateStopMarker(t, ready, "ready")

	relay, err := newProfileTCP("127.0.0.1:1", "owner-a")
	if err != nil {
		t.Fatalf("new source relay: %v", err)
	}
	port := relay.listener.Addr().(*net.TCPAddr).Port
	a := New(Config{}, logger)
	a.proc = fixture
	a.sourceGates = &sourceGateDrawing{gates: map[string]*sourceGate{
		"owner-a": {profileTCP: relay},
	}}
	type helperResult struct {
		previous *subprocess.Subprocess
		err      error
	}
	helperDone := make(chan helperResult, 1)
	helperFinished := make(chan struct{})
	stopDone := make(chan error, 1)
	stopFinished := make(chan struct{})
	stopStarted := false
	t.Cleanup(func() {
		_ = releaseRW.Close()
		_ = holdRW.Close()
		_ = fixture.Stop(context.Background())
		waitSourceGateStopFinished(helperFinished, 5*time.Second)
		if stopStarted {
			waitSourceGateStopFinished(stopFinished, 5*time.Second)
		}
		relay.close()
	})

	go func() {
		previous, err := a.stopBeforeSourcePublish(context.Background(), 0, true)
		helperDone <- helperResult{previous: previous, err: err}
		close(helperFinished)
	}()
	waitSourceGateStopMarker(t, term, "term")
	assertSourceGatePortBusy(t, port)
	if a.entryLaunchMu.TryLock() {
		a.entryLaunchMu.Unlock()
		t.Fatal("entry launch lock was not held while stopBeforeSourcePublish waited for the child")
	}

	secondStarted := make(chan struct{})
	stopStarted = true
	go func() {
		close(secondStarted)
		stopDone <- a.Stop(context.Background())
		close(stopFinished)
	}()
	<-secondStarted
	select {
	case err := <-stopDone:
		t.Fatalf("Adapter.Stop returned before the held child was released: %v", err)
	default:
	}

	if err := releaseRW.Close(); err != nil {
		t.Fatalf("close release fifo: %v", err)
	}
	var helper helperResult
	if !waitSourceGateStopFinished(helperFinished, 5*time.Second) {
		t.Fatal("stopBeforeSourcePublish did not finish after release")
	}
	helper = <-helperDone
	if helper.err != nil {
		t.Fatalf("stopBeforeSourcePublish: %v", helper.err)
	}
	if helper.previous != fixture {
		t.Fatal("stopBeforeSourcePublish did not return the active fixture")
	}
	if !waitSourceGateStopFinished(stopFinished, 5*time.Second) {
		t.Fatal("Adapter.Stop did not finish after stopBeforeSourcePublish")
	}
	if err := <-stopDone; err != nil {
		t.Fatalf("Adapter.Stop: %v", err)
	}
	assertSourceGatePortFree(t, port)
}

func waitSourceGateStopFinished(done <-chan struct{}, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func waitSourceGateStopMarker(t *testing.T, path, want string) {
	deadline := time.NewTimer(5 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		if got, err := os.ReadFile(path); err == nil && string(got) == want {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for fixture marker %q", want)
		case <-ticker.C:
		}
	}
}

func assertSourceGatePortBusy(t *testing.T, port int) {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err == nil {
		_ = l.Close()
		t.Fatalf("source gate port %d was released while Stop was waiting", port)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("source gate port probe failed for an unrelated reason: %v", err)
	}
}

func assertSourceGatePortFree(t *testing.T, port int) {
	t.Helper()
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatalf("source gate port %d remained occupied after both Stops: %v", port, err)
	}
	_ = l.Close()
}
