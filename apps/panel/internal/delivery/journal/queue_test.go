package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestQueueDropsOldestAndConfirmsOnlyTheSentPrefix(t *testing.T) {
	id := uuid.New()
	q := NewQueue(2)
	ua := "first"
	q.Record(id, "raw", "127.0.0.1", &ua)
	ua = "mutated"
	q.Touch(id, strings.Repeat("a", 64), "test")
	old := q.peek()
	if got := *old.Events[0].UserAgent; got != "first" {
		t.Fatal("queue retained caller's pointer")
	}
	q.Record(id, "plain", "", nil)
	q.Record(id, "raw", "", nil)
	q.confirm(old.Events[1].Sequence)
	next := q.peek()
	if q.Dropped() != 2 || len(next.Events) != 2 || next.Events[0].Sequence != 3 || next.Events[1].Sequence != 4 {
		t.Fatal("old ACK discarded newer requests")
	}
	q.confirm(4)
	if len(q.peek().Events) != 0 {
		t.Fatal("confirmed records remain")
	}
	q.Record(id, "raw", "", ptrOf(strings.Repeat("a", maxAgentBytes+1)))
	q.Touch(id, "unhashed-device", "test")
	q.Enroll(id, strings.Repeat("a", 64), strings.Repeat("\U0001f600", 128), "test")
	if q.Dropped() != 5 || len(q.peek().Events) != 0 {
		t.Fatal("invalid observations entered the queue")
	}
}

func ptrOf(s string) *string { return &s }

func TestSenderRequiresExactCommitACKAndDoesNotRedirect(t *testing.T) {
	q := NewQueue(maxBatch)
	id := uuid.New()
	for range maxBatch {
		q.Record(id, "raw", "", nil)
	}
	var mu sync.Mutex
	var attempts []batch
	delivered := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b batch
		if err := decodeOne(r.Body, &b); err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		attempts = append(attempts, b)
		n := len(attempts)
		mu.Unlock()
		switch n {
		case 1:
			// Advance the ring before the first ACK. A fresh peek would now
			// lose sequence 1 and send the new event in the retry.
			q.Record(id, "plain", "", nil)
			_ = json.NewEncoder(w).Encode(ack{Stream: b.Stream, Through: 999})
		case 2, 3:
			_ = json.NewEncoder(w).Encode(ack{Stream: b.Stream, Through: b.Events[len(b.Events)-1].Sequence})
			if n == 3 {
				close(delivered)
			}
		default:
			t.Error("unexpected extra POST")
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx, srv.Client(), srv.URL+Path) }()
	select {
	case <-delivered:
	case <-time.After(8 * time.Second):
		t.Fatal("missing retry")
	}
	until := time.Now().Add(2 * time.Second)
	for len(q.peek().Events) != 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != 3 || len(attempts[2].Events) != 1 || attempts[2].Events[0].Sequence != maxBatch+1 {
		t.Fatal("new observation did not follow the original retry")
	}
	a, _ := json.Marshal(attempts[0])
	b, _ := json.Marshal(attempts[1])
	if !bytes.Equal(a, b) || len(q.peek().Events) != 0 {
		t.Fatal("failed ACK changed retry content")
	}
	q.Record(id, "plain", "", nil)
	var forwarded bool
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == Path {
			http.Redirect(w, r, "/untrusted", http.StatusTemporaryRedirect)
			return
		}
		forwarded = true
	}))
	defer redirect.Close()
	c := *redirect.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if post(t.Context(), &c, redirect.URL+Path, q.peek()) == nil || forwarded {
		t.Fatal("redirect dispatched a journal batch")
	}
}

func TestReceiverGuardsWireAndACK(t *testing.T) {
	q := NewQueue(3)
	id := uuid.New()
	q.Touch(id, strings.Repeat("b", 64), "family")
	q.Enroll(id, strings.Repeat("c", 64), "synthetic", "family")
	valid := q.peek()
	handler := receiver(func(context.Context, batch) error { return errors.New("database unavailable") })
	check := func(b []byte, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, Path, bytes.NewReader(b))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status=%d want=%d", w.Code, want)
		}
		if want != 200 && w.Body.Len() != 0 {
			t.Error("receiver leaked error detail")
		}
	}
	raw, _ := json.Marshal(valid)
	check(raw, 503)
	check(append(raw, []byte(" true")...), 400)
	check([]byte(`{"stream":"`+valid.Stream.String()+`","events":[`+strings.Repeat("{},", maxBatch)+"{}]}"), 400)
	bad := q.peek()
	bad.Events[1].Sequence++
	raw, _ = json.Marshal(bad)
	check(raw, 400)
	bad = q.peek()
	bad.Events[0].HWID = "unexpected"
	raw, _ = json.Marshal(bad)
	check(raw, 400)
	handler = receiver(func(ctx context.Context, b batch) error { return nil })
	raw, _ = json.Marshal(valid)
	check(raw, 200)
}
