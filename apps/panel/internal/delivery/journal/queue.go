// Package journal carries fetch history and device observations from the public
// subscription edge to the API role. Only the API role connects to PostgreSQL.
package journal

import (
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	DefaultCapacity = 2048
	maxBatch        = 64
	maxAgentBytes   = 16 << 10
)

type event struct {
	Sequence   int64     `json:"seq"`
	UserID     uuid.UUID `json:"userId"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	Format     string    `json:"format,omitempty"`
	IP         string    `json:"ip,omitempty"`
	UserAgent  *string   `json:"userAgent,omitempty"`
	DeviceHash string    `json:"deviceHash,omitempty"`
	Family     string    `json:"family,omitempty"`
	TokenHash  string    `json:"tokenHash,omitempty"`
	HWID       string    `json:"hwid,omitempty"`
}

type batch struct {
	Stream uuid.UUID `json:"stream"`
	Events eventList `json:"events"`
}

type ack struct {
	Stream  uuid.UUID `json:"stream"`
	Through int64     `json:"through"`
}

// Queue is a bounded oldest-first ring. The stream UUID belongs to this
// process instance. A restart starts a new sequence and discards its RAM tail.
type Queue struct {
	mu           sync.Mutex
	stream       uuid.UUID
	ring         []event
	first, count int
	next         int64
	dropped      uint64
	wake         chan struct{}
	running      bool
}

func NewQueue(capacity int) *Queue {
	if capacity < 1 {
		capacity = DefaultCapacity
	}
	return &Queue{stream: uuid.New(), ring: make([]event, capacity), wake: make(chan struct{}, 1)}
}

// Capacity is fixed for the lifetime of the queue.
func (q *Queue) Capacity() int { return len(q.ring) }

func (q *Queue) Record(userID uuid.UUID, format, ip string, userAgent *string) {
	e := event{Kind: "fetch", UserID: userID, Format: format, IP: ip, UserAgent: userAgent}
	q.push(e)
}

// Touch carries the user-scoped HWID hash already present in the snapshot.
func (q *Queue) Touch(userID uuid.UUID, deviceHash, clientFamily string) {
	q.push(event{Kind: "touch", UserID: userID, DeviceHash: deviceHash, Family: clientFamily})
}

// Enroll defers authority to the current token and device policy at the API.
func (q *Queue) Enroll(userID uuid.UUID, tokenSHA256, hwid, clientFamily string) {
	q.push(event{Kind: "enroll", UserID: userID, TokenHash: tokenSHA256, HWID: hwid, Family: clientFamily})
}

func (q *Queue) Dropped() uint64 {
	_, dropped := q.Stats()
	return dropped
}

// Stats counts outstanding and discarded events under one lock. An event
// stays pending until the API confirms its batch transaction.
func (q *Queue) Stats() (pending int, dropped uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.count, q.dropped
}

func (q *Queue) push(e event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !e.validFields() {
		q.dropped++
		return
	}
	// The caller may reuse its header pointer. Cloning also releases large
	// backing strings when a parser passed a small substring.
	if e.UserAgent != nil {
		value := strings.Clone(*e.UserAgent)
		e.UserAgent = &value
	}
	e.Format, e.IP, e.DeviceHash = strings.Clone(e.Format), strings.Clone(e.IP), strings.Clone(e.DeviceHash)
	e.HWID, e.TokenHash, e.Family = strings.Clone(e.HWID), strings.Clone(e.TokenHash), strings.Clone(e.Family)
	e.At = time.Now().UTC().Truncate(time.Microsecond)
	q.next++
	e.Sequence = q.next
	if q.count == len(q.ring) {
		q.first = (q.first + 1) % len(q.ring)
		q.count--
		q.dropped++
	}
	q.ring[(q.first+q.count)%len(q.ring)] = e
	q.count++
	if q.count >= maxBatch {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}

func (q *Queue) peek() batch {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := min(q.count, maxBatch)
	b := batch{Stream: q.stream, Events: make([]event, 0, n)}
	firstN := min(n, len(q.ring)-q.first)
	b.Events = append(b.Events, q.ring[q.first:q.first+firstN]...)
	b.Events = append(b.Events, q.ring[:n-firstN]...)
	return b
}

func (q *Queue) confirm(seq int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.confirmLocked(seq)
}

func (q *Queue) confirmLocked(seq int64) {
	for q.count > 0 && q.ring[q.first].Sequence <= seq {
		q.ring[q.first] = event{}
		q.first = (q.first + 1) % len(q.ring)
		q.count--
	}
}

func validText(s string, maxBytes int) bool {
	return len(s) <= maxBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// Fastify applies the device header bound in UTF-16 code units.
func validDeviceID(s string) bool {
	if s == "" || !validText(s, 3*255) {
		return false
	}
	units := 0
	for _, r := range s {
		units += utf16.RuneLen(r)
	}
	return units <= 255
}

func digest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (e event) validFields() bool {
	if e.UserID == uuid.Nil || !validText(e.Family, 256) || utf8.RuneCountInString(e.Family) > 64 {
		return false
	}
	switch e.Kind {
	case "fetch":
		return e.Format != "" && validText(e.Format, 32) && validText(e.IP, 45) && (e.UserAgent == nil || validText(*e.UserAgent, maxAgentBytes)) &&
			e.DeviceHash == "" && e.HWID == "" && e.TokenHash == "" && e.Family == ""
	case "touch", "enroll":
		if e.Format != "" || e.IP != "" || e.UserAgent != nil {
			return false
		}
		if e.Kind == "touch" {
			return digest(e.DeviceHash) && e.TokenHash == "" && e.HWID == ""
		}
		return digest(e.TokenHash) && e.DeviceHash == "" && validDeviceID(e.HWID)
	}
	return false
}

func (b batch) valid() bool {
	if b.Stream == uuid.Nil || len(b.Events) == 0 || len(b.Events) > maxBatch {
		return false
	}
	for i, e := range b.Events {
		if e.Sequence <= 0 || e.At.IsZero() || e.At.Year() < 1 || !e.validFields() {
			return false
		}
		if i > 0 && e.Sequence != b.Events[i-1].Sequence+1 {
			return false
		}
	}
	return true
}

// firstNew returns the suffix which was not part of a previously committed POST.
func (b batch) firstNew(through int64) []event {
	i := slices.IndexFunc(b.Events, func(e event) bool { return e.Sequence > through })
	if i < 0 {
		return nil
	}
	return b.Events[i:]
}
