package journal

import (
	"crypto/sha256"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
)

// A staged record has no position in the delivery stream until the entire
// HTTP write completes. Slow clients must not hold up other subscribers.
type Transfer struct {
	history *History
	event   event
	file    string
	sum     [32]byte
	once    sync.Once
}

// The checksum binds the final sequence to the staged event. The rename is
// the single transition from uncertain to eligible for journal replay.
func completedName(seq int64, sum [32]byte) string {
	prefix := fmt.Sprintf("%019d", seq)
	return fmt.Sprintf("%s-%x.fetch", prefix, sha256.Sum256(append([]byte(prefix), sum[:]...)))
}

func (h *History) Begin(id uuid.UUID, format, ip string, agent *string) (*Transfer, error) {
	h.storage.RLock()
	defer h.storage.RUnlock()
	q := h.q
	e := event{At: time.Now().UTC().Truncate(time.Microsecond), Kind: "fetch", UserID: id, Format: format, IP: ip}
	if agent != nil {
		v := *agent
		e.UserAgent = &v
	}
	q.mu.Lock()
	if h.failed || q.count+h.writing+h.uncertain >= q.Capacity() || q.next >= math.MaxInt64-1-int64(h.writing) || !e.validFields() {
		h.refused++
		q.mu.Unlock()
		return nil, errHistory
	}
	// Reserve capacity before releasing the queue. Only the sole writer can
	// use the legacy stage path. Concurrent requests need their own files.
	stem := uuid.NewString()
	stage := stageName
	if h.writing > 0 {
		stage += "-" + stem
	}
	h.writing++
	q.mu.Unlock()

	tx := &Transfer{history: h, event: e, file: stem + ".writing"}
	err := h.stage(tx, stage)
	q.mu.Lock()
	defer q.mu.Unlock()
	if err != nil || h.failed {
		h.failed = true
		h.writing--
		h.refused++
		if err == nil {
			h.uncertain++
		}
		return nil, errHistory
	}
	return tx, nil
}

func (h *History) Transfers() (writing, uncertain int) {
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	return h.writing, h.uncertain
}

// Abort also runs on a handler panic. A completed transfer cannot be reused.
func (tx *Transfer) Abort() { tx.once.Do(func() { tx.finish(false) }) }

// CancelBeforeWrite discards a staged transfer after an authorization refusal.
// Call it before WriteFile, while no profile bytes have been sent.
func (tx *Transfer) CancelBeforeWrite() {
	tx.once.Do(func() { tx.discard(false) })
}

func (tx *Transfer) discard(writeFailed bool) {
	h := tx.history
	h.storage.RLock()
	defer h.storage.RUnlock()
	h.q.mu.Lock()
	defer h.q.mu.Unlock()

	h.writing--
	if writeFailed {
		h.writeErrors.Add(1)
	}
	if h.root.Remove(tx.file) != nil || h.lock.Sync() != nil {
		h.failed = true
		h.uncertain++
	}
}

func (tx *Transfer) finish(complete bool) {
	if !complete {
		tx.discard(true)
		return
	}
	h := tx.history
	h.storage.RLock()
	defer h.storage.RUnlock()
	q := h.q
	q.mu.Lock()
	h.writes.Add(1)
	e := tx.event
	e.Sequence = q.next + int64(len(h.completing)) + 1
	name := completedName(e.Sequence, tx.sum)
	if h.failed || h.root.Rename(tx.file, name) != nil {
		h.failed = true
		h.writing--
		h.uncertain++
		q.mu.Unlock()
		return
	}
	// Renames are ordered. The directory sync covers this rename and every
	// preceding one. No event is visible to the sender before that barrier.
	h.files[e.Sequence] = name
	h.completing = append(h.completing, e)
	q.mu.Unlock()
	err := h.lock.Sync()
	q.mu.Lock()
	defer q.mu.Unlock()
	h.publishThrough(e.Sequence, err)
}

// Caller holds q.mu. A later sync may have already published this prefix.
// Never publish across a failed barrier. Leave the files for recovery.
func (h *History) publishThrough(seq int64, err error) {
	q := h.q
	if err != nil || h.failed {
		h.failed = true
		h.uncertain += len(h.completing)
		h.writing -= len(h.completing)
		h.completing = nil
		return
	}
	for q.next < seq {
		e := h.completing[0]
		h.completing[0] = event{}
		h.completing = h.completing[1:]
		h.writing--
		q.next = e.Sequence
		q.ring[(q.first+q.count)%len(q.ring)] = e
		q.count++
	}
	if q.count >= maxBatch {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}
