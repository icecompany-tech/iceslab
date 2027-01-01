package journal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
)

// History is a separate fetch-only stream. Device enrollment and HWID
// observations never go to disk. The directory belongs to one sub instance.
type History struct {
	// Keep the directory lock until concurrent storage operations have finished.
	storage            sync.RWMutex
	completing         []event
	q                  *Queue
	root               *os.Root
	lock               *os.File
	failed             bool
	refused            uint64
	writes             atomic.Uint64
	writeErrors        atomic.Uint64
	files              map[int64]string
	writing, uncertain int
}

var errHistory = errors.New("subscription fetch journal unavailable")

func OpenHistory(path string, capacity int) (*History, error) {
	if capacity < 1 || capacity > 32768 {
		return nil, errHistory
	}
	root, lock, err := lockHistory(path)
	if err != nil {
		return nil, errHistory
	}
	h := &History{q: NewQueue(capacity), root: root, lock: lock, files: make(map[int64]string)}
	if err := h.restore(); err != nil {
		h.Close()
		return nil, errHistory
	}
	return h, nil
}

// Close only after the HTTP server and sender have stopped.
func (h *History) Close() {
	h.storage.Lock()
	defer h.storage.Unlock()
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	h.failed = true
	_ = h.root.Close()
	_ = h.lock.Close()
}

func historyName(seq int64) string { return fmt.Sprintf("%019d.fetch", seq) }

const stageName = ".fetch-pending"

func (h *History) restore() error {
	names, err := h.lock.Readdirnames(h.q.Capacity() + 2)
	if err != nil && err != io.EOF || len(names) > h.q.Capacity()+1 {
		return errHistory
	}
	slices.Sort(names)
	for _, name := range names {
		info, err := h.root.Lstat(name)
		if err != nil || !privateHistoryFile(info) {
			return errHistory
		}
		// A crash before rename cannot have returned a successful file response.
		if isHistoryStage(name) {
			if h.root.Remove(name) != nil || h.lock.Sync() != nil {
				return errHistory
			}
			continue
		}
		if info.Size() > 128<<10 || h.q.count+h.uncertain >= h.q.Capacity() {
			return errHistory
		}
		data, err := h.root.ReadFile(name)
		if err != nil || len(data) <= sha256.Size {
			return errHistory
		}
		raw := data[sha256.Size:]
		sum := sha256.Sum256(raw)
		var b batch
		if !bytes.Equal(data[:sha256.Size], sum[:]) || decodeOne(bytes.NewReader(raw), &b) != nil || b.Stream == uuid.Nil || len(b.Events) != 1 {
			return errHistory
		}
		e := b.Events[0]
		if e.Kind != "fetch" || !e.validFields() || e.At.IsZero() || e.At.Year() < 1 {
			return errHistory
		}
		if stem, ok := strings.CutSuffix(name, ".writing"); ok {
			id, err := uuid.Parse(stem)
			if err != nil || id == uuid.Nil || id.String() != stem || e.Sequence != 0 {
				return errHistory
			}
			// The process was interrupted before it could record the write result.
			// Keep the evidence private and out of the confirmed download report.
			h.uncertain++
			continue
		}
		if e.Sequence == 0 {
			if len(name) != 90 {
				return errHistory
			}
			seq, err := strconv.ParseInt(name[:19], 10, 64)
			if err != nil || name != completedName(seq, sum) {
				return errHistory
			}
			e.Sequence = seq
		} else if name != historyName(e.Sequence) {
			// Backward compatibility for a previously queued, numbered batch.
			return errHistory
		}
		if e.Sequence < 1 || e.Sequence >= math.MaxInt64 || h.q.count > 0 && (b.Stream != h.q.stream || e.Sequence != h.q.next+1) {
			return errHistory
		}
		h.files[e.Sequence] = name
		h.q.stream = b.Stream
		h.q.next = e.Sequence
		h.q.ring[h.q.count] = e
		h.q.count++
	}
	return nil
}

// Accept the legacy single-writer stage and only our canonical new names.
// Neither can have reached the HTTP body before the rename to .writing.
func isHistoryStage(name string) bool {
	if name == stageName {
		return true
	}
	stem, ok := strings.CutPrefix(name, stageName+"-")
	if !ok {
		return false
	}
	id, err := uuid.Parse(stem)
	return err == nil && id != uuid.Nil && id.String() == stem
}

func (h *History) stage(tx *Transfer, stage string) error {
	raw, err := json.Marshal(batch{Stream: h.q.stream, Events: eventList{tx.event}})
	if err != nil {
		return errHistory
	}
	tx.sum = sha256.Sum256(raw)
	f, err := h.root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errHistory
	}
	_, err = f.Write(append(tx.sum[:], raw...))
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil {
		return errHistory
	}
	if h.root.Rename(stage, tx.file) != nil || h.lock.Sync() != nil {
		return errHistory
	}
	return nil
}

// HistoryStatus is a single observation of the disk queue. Reading pending
// before a transfer finishes and writing afterwards can incorrectly report
// both as zero while the event still awaits confirmation.
type HistoryStatus struct {
	Pending, Writing, Uncertain  int
	Refused, Writes, WriteErrors uint64
	Failed                       bool
}

func (h *History) Status() HistoryStatus {
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	return HistoryStatus{Pending: h.q.count, Writing: h.writing, Uncertain: h.uncertain, Refused: h.refused,
		Writes: h.writes.Load(), WriteErrors: h.writeErrors.Load(), Failed: h.failed}
}

func (h *History) Writes() (complete, failed uint64) {
	return h.writes.Load(), h.writeErrors.Load()
}

func (h *History) Stats() (pending int, refused uint64, failed bool) {
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	return h.q.count, h.refused, h.failed
}

func (h *History) Run(ctx context.Context, client *http.Client, endpoint string) error {
	return h.q.run(ctx, client, endpoint, h.confirm)
}

func (h *History) confirm(seq int64) error {
	q := h.q
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := 0; i < q.count; i++ {
		e := q.ring[(q.first+i)%len(q.ring)]
		if e.Sequence > seq {
			break
		}
		if h.root.Remove(h.files[e.Sequence]) != nil {
			h.failed = true
			return errHistory
		}
		delete(h.files, e.Sequence)
	}
	if h.lock.Sync() != nil {
		h.failed = true
		return errHistory
	}
	q.confirmLocked(seq)
	return nil
}
