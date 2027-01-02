//go:build linux

package journal

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func historyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("private directory")
	}
	return dir
}

func testHistory(t *testing.T, dir string, capacity int) *History {
	t.Helper()
	h, err := OpenHistory(dir, capacity)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestFetchJournalRestoresOnlyUnconfirmed(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 3)
	defer h.Close()
	if competing, err := OpenHistory(dir, 3); err == nil {
		competing.Close()
		t.Fatal("two writers")
	}
	id, agent := uuid.New(), "fixture"
	for range 3 {
		if appendTestFile(h, id, "raw", "127.0.0.1", &agent) != nil {
			t.Fatal("append")
		}
	}
	agent = "changed"
	before := h.q.peek()
	if appendTestFile(h, id, "raw", "", nil) == nil {
		t.Fatal("discarded oldest fetch")
	}
	if pending, refused, failed := h.Stats(); pending != 3 || refused != 1 || failed {
		t.Fatal("wrong capacity signal")
	}
	if h.confirm(1) != nil {
		t.Fatal("confirm")
	}
	h.Close()
	if os.WriteFile(filepath.Join(dir, stageName), []byte("aborted"), 0600) != nil {
		t.Fatal("partial write")
	}
	recovered := testHistory(t, dir, 3)
	defer recovered.Close()
	if appendTestFile(recovered, id, "plain", "", nil) != nil {
		t.Fatal("resume")
	}
	b := recovered.q.peek()
	if b.Stream != before.Stream || len(b.Events) != 3 || b.Events[0].Sequence != 2 || b.Events[1].Sequence != 3 || b.Events[2].Sequence != 4 ||
		*b.Events[0].UserAgent != "fixture" || b.Events[0].At != before.Events[1].At || b.Events[0].UserID != id || b.Events[2].UserAgent != nil {
		t.Fatal("changed identity or order")
	}
	if recovered.confirm(4) != nil {
		t.Fatal("flush")
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
		t.Fatal("private records remain after ACK")
	}
}

func TestFetchJournalRejectsInvalidStorage(t *testing.T) {
	reject := func(dir string, capacity int) {
		t.Helper()
		if h, err := OpenHistory(dir, capacity); err == nil {
			h.Close()
			t.Fatal("unsafe journal accepted")
		}
	}
	dir := historyDir(t)
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(dir, link) != nil {
		t.Fatal("symlink")
	}
	reject(link, 3)
	if os.Chmod(dir, 0750) != nil {
		t.Fatal("chmod")
	}
	reject(dir, 3)
	for _, kind := range []string{"corrupt", "gap", "symlink", "hardlink", "readable", "renamed", "too-many", "foreign-stream"} {
		dir := historyDir(t)
		h := testHistory(t, dir, 3)
		for range 3 {
			if appendTestFile(h, uuid.New(), "raw", "", nil) != nil {
				t.Fatal("seed")
			}
		}
		h.Close()
		file := filepath.Join(dir, h.files[2])
		var err error
		switch kind {
		case "corrupt":
			err = os.WriteFile(file, []byte("damaged"), 0600)
		case "gap":
			err = os.Remove(file)
		case "symlink":
			if os.Remove(file) != nil {
				t.Fatal("remove")
			}
			err = os.Symlink(h.files[1], file)
		case "hardlink":
			err = os.Link(file, filepath.Join(t.TempDir(), "copy"))
		case "readable":
			err = os.Chmod(file, 0644)
		case "renamed":
			err = os.Rename(file, filepath.Join(dir, historyName(4)))
		case "too-many":
			reject(dir, 2)
			continue
		case "foreign-stream":
			other := historyDir(t)
			writer := testHistory(t, other, 2)
			for range 2 {
				if appendTestFile(writer, uuid.New(), "raw", "", nil) != nil {
					t.Fatal("seed other")
				}
			}
			writer.Close()
			err = os.Rename(filepath.Join(other, writer.files[2]), file)
		}
		if err != nil {
			t.Fatal("prepare", kind)
		}
		reject(dir, 3)
	}
}

func TestFetchJournalConcurrentStagingRecovery(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 4)
	if _, err := h.Begin(uuid.New(), "raw", "", nil); err != nil {
		t.Fatal("interrupted transfer")
	}
	id := uuid.New()
	if appendTestFile(h, id, "raw", "", nil) != nil {
		t.Fatal("completed transfer")
	}
	h.Close()
	// Both stages crashed before the first response byte. The separate
	// .writing file has already crossed that boundary and must survive.
	for range 2 {
		if os.WriteFile(filepath.Join(dir, stageName+"-"+uuid.NewString()), []byte("partial"), 0600) != nil {
			t.Fatal("stage")
		}
	}
	recovered := testHistory(t, dir, 4)
	b := recovered.q.peek()
	if len(b.Events) != 1 || b.Events[0].UserID != id || b.Events[0].Sequence != 1 {
		t.Fatal("wrong recovery")
	}
	if w, u := recovered.Transfers(); w != 0 || u != 1 {
		t.Fatal("staged bytes counted or uncertain file deleted")
	}
	recovered.Close()
	invalid := filepath.Join(dir, stageName+"-foreign")
	if os.WriteFile(invalid, []byte("foreign"), 0600) != nil {
		t.Fatal("invalid stage")
	}
	if other, err := OpenHistory(dir, 4); err == nil {
		other.Close()
		t.Fatal("unsafe staging name accepted")
	}
	if _, err := os.Stat(invalid); err != nil {
		t.Fatal("removed unowned stage")
	}
}

func TestFetchJournalStatusDuringPublish(t *testing.T) {
	h := testHistory(t, historyDir(t), 1)
	defer h.Close()
	tx, err := h.Begin(uuid.New(), "raw", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.Status(); got != (HistoryStatus{Writing: 1}) {
		t.Fatal("missing active writer")
	}
	done := make(chan struct{})
	go func() { defer close(done); tx.WriteFile(httptest.NewRecorder(), "ok") }()
	until := time.Now().Add(4 * time.Second)
	for {
		if time.Now().After(until) {
			t.Fatal("publish timeout")
		}
		s := h.Status()
		// The HTTP flush can finish before the directory sync. The slot
		// must remain occupied in all three states until API confirmation.
		switch s {
		case HistoryStatus{Writing: 1}, HistoryStatus{Writing: 1, Writes: 1}, HistoryStatus{Pending: 1, Writes: 1}:
		default:
			t.Fatalf("inconsistent drain status: %+v", s)
		}
		if s.Pending == 1 {
			break
		}
		time.Sleep(time.Microsecond)
	}
	<-done
	if h.confirm(1) != nil || h.Status() != (HistoryStatus{Writes: 1}) {
		t.Fatal("drain not observed")
	}
}

func TestFetchJournalSyncOrder(t *testing.T) {
	// Model out-of-order completion of the directory fsync calls. Numbers
	// are already assigned in rename order, including the last pending item.
	h := &History{q: NewQueue(4), writing: 3, completing: []event{{Sequence: 1}, {Sequence: 2}, {Sequence: 3}}}
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	h.publishThrough(2, nil)
	if h.writing != 1 || h.q.count != 2 || h.q.next != 2 || h.q.ring[0].Sequence != 1 || h.q.ring[1].Sequence != 2 {
		t.Fatal("published beyond barrier or out of order")
	}
	h.q.confirmLocked(2)
	h.publishThrough(1, nil)
	if h.q.count != 0 || h.q.next != 2 || h.writing != 1 {
		t.Fatal("late barrier republished an acknowledged event")
	}
	h.publishThrough(3, io.ErrClosedPipe)
	if !h.failed || h.q.count != 0 || h.q.next != 2 || h.uncertain != 1 || h.writing != 0 {
		t.Fatal("published an uncertain transfer")
	}
}

func TestFetchJournalConcurrentCapacity(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 64)
	defer h.Close()
	var wg sync.WaitGroup
	for range 80 {
		wg.Go(func() { _ = appendTestFile(h, uuid.New(), "raw", "", nil) })
	}
	wg.Wait()
	if pending, refused, failed := h.Stats(); pending != 64 || refused != 16 || failed {
		t.Fatal("inexact concurrent capacity")
	}
	h.Close()
	recovered := testHistory(t, dir, 64)
	defer recovered.Close()
	if b := recovered.q.peek(); !b.valid() || len(b.Events) != 64 || b.Events[0].Sequence != 1 || b.Events[63].Sequence != 64 {
		t.Fatal("lost or duplicated sequence")
	}
}

func appendTestFile(h *History, id uuid.UUID, format, ip string, agent *string) error {
	tx, err := h.Begin(id, format, ip, agent)
	if err != nil {
		return err
	}
	tx.WriteFile(httptest.NewRecorder(), "profile")
	return nil
}

type faultWriter struct {
	http.ResponseWriter
	short, writeErr, flushErr bool
}

func (w faultWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	if w.writeErr {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}
func (w faultWriter) FlushError() error {
	if w.flushErr {
		return io.ErrClosedPipe
	}
	return nil
}

func TestFetchJournalHTTPWrites(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	defer h.Close()
	for _, w := range []faultWriter{{}, {short: true}, {writeErr: true}, {flushErr: true}} {
		tx, err := h.Begin(uuid.New(), "raw", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		tx.WriteFile(w, "response")
		tx.WriteFile(httptest.NewRecorder(), "duplicate")
		tx.Abort()
	}
	if ok, failed := h.Writes(); ok != 1 || failed != 3 {
		t.Fatal("incomplete response counted as successful")
	}
	if b := h.q.peek(); len(b.Events) != 1 || b.Events[0].Sequence != 1 {
		t.Fatal("unfinished response reached queue")
	}
	h.Close()
	copy := testHistory(t, dir, 2)
	defer copy.Close()
	if b := copy.q.peek(); len(b.Events) != 1 || b.Events[0].Sequence != 1 {
		t.Fatal("unexpected replay")
	}
}

func TestFetchJournalInterruptedTransfer(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	defer h.Close()
	first, second := uuid.New(), uuid.New()
	if _, err := h.Begin(first, "raw", "", nil); err != nil {
		t.Fatal(err)
	}
	if appendTestFile(h, second, "plain", "", nil) != nil {
		t.Fatal("other owner blocked")
	}
	if b := h.q.peek(); len(b.Events) != 1 || b.Events[0].UserID != second || b.Events[0].Sequence != 1 {
		t.Fatal("wrong completed file")
	}
	if a, u := h.Transfers(); a != 1 || u != 0 {
		t.Fatal("missing inflight file")
	}
	h.Close()
	next := testHistory(t, dir, 2)
	defer next.Close()
	if a, u := next.Transfers(); a != 0 || u != 1 {
		t.Fatal("interrupted write lost or treated as completed")
	}
	if b := next.q.peek(); len(b.Events) != 1 || b.Events[0].UserID != second {
		t.Fatal("uncertain file replayed")
	}
	if _, err := next.Begin(first, "raw", "", nil); err == nil {
		t.Fatal("uncertain event escaped capacity limit")
	}
	if next.confirm(1) != nil || appendTestFile(next, first, "raw", "", nil) != nil {
		t.Fatal("retry unavailable")
	}
	if b := next.q.peek(); len(b.Events) != 1 || b.Events[0].UserID != first || b.Events[0].Sequence != 2 {
		t.Fatal("bad retry sequence")
	}
}

func TestFetchJournalLegacyUpgrade(t *testing.T) {
	dir := historyDir(t)
	stream := uuid.New()
	e := event{Kind: "fetch", UserID: uuid.New(), Sequence: 37, At: time.Now().UTC(), Format: "raw"}
	raw, err := json.Marshal(batch{Stream: stream, Events: eventList{e}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if os.WriteFile(filepath.Join(dir, historyName(37)), append(sum[:], raw...), 0600) != nil {
		t.Fatal("seed legacy event")
	}
	h := testHistory(t, dir, 2)
	defer h.Close()
	if appendTestFile(h, uuid.New(), "plain", "", nil) != nil {
		t.Fatal("append after upgrade")
	}
	h.Close()
	next := testHistory(t, dir, 2)
	defer next.Close()
	if b := next.q.peek(); len(b.Events) != 2 || b.Stream != stream || b.Events[0].UserID != e.UserID || b.Events[1].Sequence != 38 {
		t.Fatal("changed replay identity")
	}
	if next.confirm(38) != nil {
		t.Fatal("acknowledge after upgrade")
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
		t.Fatal("legacy records not cleared")
	}
}

func TestFetchJournalWriteFailure(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	defer h.Close()
	if os.Mkdir(filepath.Join(dir, stageName), 0700) != nil {
		t.Fatal("block staging")
	}
	if appendTestFile(h, uuid.New(), "raw", "", nil) == nil {
		t.Fatal("accepted without storage")
	}
	if pending, refused, failed := h.Stats(); pending != 0 || refused != 1 || !failed {
		t.Fatal("failure not visible")
	}
}
