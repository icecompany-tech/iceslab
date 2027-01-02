//go:build linux

package xray

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

func TestPersonalSourceDeadlineClosesChildStreamWhileRestartLocked(t *testing.T) {
	a, config := pickyAdapter(t, &pickyCore{})
	dir := filepath.Dir(config)
	pipe := filepath.Join(dir, "lease-stream")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	// Keep the FIFO open until the synthetic child has opened its own writer.
	anchor, err := os.OpenFile(pipe, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = anchor.Close() })
	reader, err := os.Open(pipe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	bin := filepath.Join(dir, "xray-fifo-stub")
	const script = `#!/bin/sh
if grep -q '"sendThrough"' "$3"; then
  exec 3>"${3%/*}/lease-stream"
  printf 'open\n' >&3
  sleep 60 &
  wait
else
  exec sleep 60
fi
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.cfg.BinaryPath = bin
	a.mu.Unlock()
	applySourceTestInbounds(t, a)
	deadline := time.Now().Add(2 * time.Second)
	const revision = 7
	if err := a.addUserOnSourceWithLease(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned, sourceLease{revision, deadline}); err != nil {
		t.Fatal(err)
	}
	stream := bufio.NewReader(reader)
	ready, done := make(chan error, 1), make(chan error, 1)
	go func() {
		line, err := stream.ReadString('\n')
		if err == nil && line != "open\n" {
			err = errors.New("child did not open the stream")
		}
		ready <- err
		_, err = stream.ReadByte()
		done <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("synthetic stream did not start")
	}
	if err := anchor.Close(); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	proc := a.proc
	a.mu.Unlock()
	a.restartMu.Lock()
	func() {
		defer a.restartMu.Unlock()
		select {
		case err := <-done:
			if !errors.Is(err, io.EOF) || time.Now().Before(deadline) {
				t.Fatalf("stream ended before deadline or without EOF: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the child or its descendant kept the stream after deadline while restartMu was held")
		}
		// Keep cleanup blocked through the supervisor's normal crash-backoff.
		<-time.After(subprocess.DefaultRestartBackoff + 250*time.Millisecond)
		if proc.Running() || proc.PID() != 0 {
			t.Fatal("the supervisor respawned the expired drawing")
		}
		if err := a.regenerateLocked(context.Background()); err != nil {
			t.Fatalf("cannot rebuild the remaining drawing without the expired grant: %v", err)
		}
	}()
	if err := a.ExpirePersonalSourceLease(sourceTestUser.UserID, revision); err != nil {
		t.Fatal(err)
	}
	after := readSourceConfig(t, a)
	if bytes.Contains(after, []byte(sourceTestIP)) || bytes.Contains(after, []byte(sourceTestUser.XrayUUID)) || !a.Healthy() {
		t.Fatal("deadline cleanup retained personal access or failed to restore other listeners")
	}
}

func TestPersonalSourceOldDeadlineCannotRemoveRenewal(t *testing.T) {
	c := &pickyCore{}
	a, _ := pickyAdapter(t, c)
	applySourceTestInbounds(t, a)
	first := sourceLease{revision: 3, deadline: time.Now().Add(1500 * time.Millisecond)}
	if err := a.addUserOnSourceWithLease(sourceTestUser, "personal-in", sourceTestIP, sourceTestAssigned, first); err != nil {
		t.Fatal(err)
	}
	next := sourceLease{revision: 4, deadline: time.Now().Add(10 * time.Second)}
	validating, resume := make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(validating) })
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	a.mu.Lock()
	oldProc := a.proc
	a.cfg.RunCmd = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "-test" {
			entered()
			<-resume
		}
		return c.run(ctx, bin, args...)
	}
	a.mu.Unlock()
	renewed := make(chan error, 1)
	go func() {
		// A changed client must still take the full validation/restart path.
		changed := sourceTestUser
		changed.Username = "renewed-login"
		renewed <- a.addUserOnSourceWithLease(changed, "personal-in", sourceTestIP, sourceTestAssigned, next)
	}()
	select {
	case <-validating:
	case <-time.After(3 * time.Second):
		t.Fatal("renewal did not reach validation")
	}
	<-time.After(time.Until(first.deadline))
	expired, expiring := make(chan error, 1), make(chan struct{})
	go func() {
		close(expiring)
		expired <- a.ExpirePersonalSourceLease(sourceTestUser.UserID, first.revision)
	}()
	<-expiring
	finish()
	for _, done := range []<-chan error{renewed, expired} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("concurrent expiry and renewal did not finish")
		}
	}
	a.mu.Lock()
	newProc := a.proc
	unchanged := a.sourceLeases[sourceTestUser.UserID] == next && newProc != nil && newProc != oldProc
	a.mu.Unlock()
	if !unchanged || !newProc.Running() || !bytes.Contains(readSourceConfig(t, a), []byte(sourceTestIP)) {
		t.Fatal("the old process deadline or cleanup removed the renewed personal source")
	}
}
