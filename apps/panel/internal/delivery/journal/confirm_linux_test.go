//go:build linux

package journal

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func confirmLinuxGate(t *testing.T, h *History, seq int64, syncDir func() error) (<-chan error, func()) {
	t.Helper()
	started := make(chan struct{})
	releaseGate := make(chan struct{})
	done := make(chan error, 1)
	finished := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseGate) }) }
	go func() {
		defer close(finished)
		done <- h.confirmWithSync(seq, func() error {
			close(started)
			<-releaseGate
			return syncDir()
		})
	}()
	t.Cleanup(func() {
		release()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-finished:
		case <-timer.C:
			t.Error("confirmWithSync did not finish")
		}
	})
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-started:
		return done, release
	case <-timer.C:
		t.Fatal("confirmWithSync did not enter sync")
		return nil, release
	}
}

func confirmLinuxResult(t *testing.T, done <-chan error) error {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.Fatal("confirmWithSync did not return")
		return errHistory
	}
}

func confirmLinuxStatus(t *testing.T, h *History) HistoryStatus {
	t.Helper()
	done := make(chan HistoryStatus, 1)
	go func() { done <- h.Status() }()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case status := <-done:
		return status
	case <-timer.C:
		t.Fatal("Status blocked while Sync was delayed")
		return HistoryStatus{}
	}
}

func confirmLinuxBegin(t *testing.T, h *History) (*Transfer, error) {
	t.Helper()
	done := make(chan struct {
		tx  *Transfer
		err error
	}, 1)
	go func() {
		tx, err := h.Begin(uuid.New(), "raw", "", nil)
		done <- struct {
			tx  *Transfer
			err error
		}{tx: tx, err: err}
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case result := <-done:
		return result.tx, result.err
	case <-timer.C:
		t.Fatal("Begin blocked while Sync was delayed")
		return nil, errHistory
	}
}

func confirmLinuxAppend(t *testing.T, h *History) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- appendTestFile(h, uuid.New(), "raw", "", nil) }()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.Fatal("new fetch blocked while Sync was delayed")
		return errHistory
	}
}

func TestHistoryConfirmWithSyncFullQueue(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	t.Cleanup(h.Close)
	if err := appendTestFile(h, uuid.New(), "raw", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := appendTestFile(h, uuid.New(), "raw", "", nil); err != nil {
		t.Fatal(err)
	}
	batch := h.q.peek()
	if len(batch.Events) != 2 {
		t.Fatal("full queue was not populated")
	}
	done, release := confirmLinuxGate(t, h, batch.Events[0].Sequence, h.lock.Sync)
	if got := confirmLinuxStatus(t, h); got.Pending != 2 || got.Writes != 2 || got.Failed {
		t.Fatal("Status changed while Sync was delayed")
	}
	if tx, err := confirmLinuxBegin(t, h); err == nil {
		if tx != nil {
			tx.Abort()
		}
		t.Fatal("full queue accepted a fetch before Sync")
	}
	release()
	if err := confirmLinuxResult(t, done); err != nil {
		t.Fatal("confirm failed")
	}
	if got := confirmLinuxStatus(t, h); got.Pending != 1 || got.Writes != 2 || got.Failed {
		t.Fatal("confirmed prefix did not free exactly one slot")
	}
	repeated := h.q.peek()
	if err := h.confirmWithSync(batch.Events[0].Sequence, h.lock.Sync); err != nil {
		t.Fatal("repeated ACK was not idempotent")
	}
	if expired := h.q.peek(); len(expired.Events) != len(repeated.Events) || len(expired.Events) == 0 || expired.Events[0].Sequence != repeated.Events[0].Sequence {
		t.Fatal("repeated ACK changed the queue")
	}
	if err := h.confirmWithSync(0, h.lock.Sync); err == nil {
		t.Fatal("expired ACK was accepted")
	}
	if err := h.confirmWithSync(batch.Events[1].Sequence+1, h.lock.Sync); err == nil {
		t.Fatal("ACK beyond next was accepted")
	}
	if err := confirmLinuxAppend(t, h); err != nil {
		t.Fatal("free slot rejected a fetch")
	}
	if tx, err := confirmLinuxBegin(t, h); err == nil {
		if tx != nil {
			tx.Abort()
		}
		t.Fatal("more than the confirmed prefix became available")
	}
}

func TestHistoryConfirmWithSyncKeepsLaterFetch(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	t.Cleanup(h.Close)
	if err := appendTestFile(h, uuid.New(), "raw", "", nil); err != nil {
		t.Fatal(err)
	}
	batch := h.q.peek()
	if len(batch.Events) != 1 {
		t.Fatal("initial queue was not populated")
	}
	done, release := confirmLinuxGate(t, h, batch.Events[0].Sequence, h.lock.Sync)
	if got := confirmLinuxStatus(t, h); got.Pending != 1 || got.Writes != 1 || got.Failed {
		t.Fatal("initial queue changed before Sync")
	}
	if err := confirmLinuxAppend(t, h); err != nil {
		t.Fatal("unfilled queue rejected a fetch while Sync was delayed")
	}
	if got := confirmLinuxStatus(t, h); got.Pending != 2 || got.Writes != 2 || got.Failed {
		t.Fatal("later fetch was acknowledged before Sync")
	}
	before := h.q.peek()
	if len(before.Events) != 2 || before.Events[0].Sequence != batch.Events[0].Sequence {
		t.Fatal("later fetch displaced the unconfirmed prefix")
	}
	release()
	if err := confirmLinuxResult(t, done); err != nil {
		t.Fatal("confirm failed")
	}
	after := h.q.peek()
	if len(after.Events) != 1 || after.Events[0].Sequence != before.Events[1].Sequence {
		t.Fatal("later fetch was confirmed with the prefix")
	}
	tail := after.Events[0]
	h.Close()
	reopened := testHistory(t, dir, 2)
	t.Cleanup(reopened.Close)
	restored := reopened.q.peek()
	if len(restored.Events) != 1 || restored.Events[0].Sequence != tail.Sequence || restored.Events[0].UserID != tail.UserID {
		t.Fatal("reopened journal did not preserve the exact tail owner and sequence")
	}
}

func TestHistoryConfirmWithSyncFailureIsFailClosed(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	t.Cleanup(h.Close)
	if err := appendTestFile(h, uuid.New(), "raw", "", nil); err != nil {
		t.Fatal(err)
	}
	batch := h.q.peek()
	if len(batch.Events) != 1 {
		t.Fatal("initial queue was not populated")
	}
	syncErr := errors.New("synthetic sync failure")
	done, release := confirmLinuxGate(t, h, batch.Events[0].Sequence, func() error { return syncErr })
	if got := confirmLinuxStatus(t, h); got.Pending != 1 || got.Writes != 1 || got.Failed {
		t.Fatal("queue changed before failed Sync")
	}
	release()
	if err := confirmLinuxResult(t, done); err == nil {
		t.Fatal("failed Sync was acknowledged")
	}
	if got := confirmLinuxStatus(t, h); got.Pending != 1 || got.Writes != 1 || !got.Failed {
		t.Fatal("failed Sync did not keep the queue fail closed")
	}
	if tx, err := confirmLinuxBegin(t, h); err == nil {
		if tx != nil {
			tx.Abort()
		}
		t.Fatal("failed journal accepted a new fetch")
	}
}
