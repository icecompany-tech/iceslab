package telegram_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
)

type safeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestAnAlertIsTheOldBackendsMessage(t *testing.T) {
	got := make(chan map[string]any, 1)
	paths := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		paths <- r.URL.Path
		got <- body
	}))
	defer srv.Close()
	telegram.NewAt(srv.URL, "tok", "42", slog.New(slog.NewTextHandler(io.Discard, nil))).Alert("hello")
	select {
	case body := <-got:
		if body["chat_id"] != "42" || body["text"] != "hello" || body["parse_mode"] != "Markdown" || body["disable_web_page_preview"] != true {
			t.Fatalf("%v", body)
		}
		if path := <-paths; path != "/bottok/sendMessage" {
			t.Fatalf("%s", path)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing sent")
	}
}

func TestNotConfiguredMeansNothingIsSent(t *testing.T) {
	calls := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls <- struct{}{} }))
	defer srv.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	telegram.NewAt(srv.URL, "", "42", logger).Alert("x")
	telegram.NewAt(srv.URL, "tok", "", logger).Alert("x")
	select {
	case <-calls:
		t.Fatal("sent without a token or a chat")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAFailureDoesNotLogTheToken(t *testing.T) {
	var log safeLog
	telegram.NewAt("http://127.0.0.1:1", "secret-token", "42", slog.New(slog.NewTextHandler(&log, nil))).Alert("x")
	deadline := time.Now().Add(6 * time.Second)
	for log.String() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if log.String() == "" {
		t.Fatal("the failure was not logged")
	}
	if strings.Contains(log.String(), "secret-token") {
		t.Fatalf("the token got out: %s", log.String())
	}
}
