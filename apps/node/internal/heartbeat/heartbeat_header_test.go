package heartbeat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestPollOnceKeepsAgentStartTimeAcrossRequests(t *testing.T) {
	var mu sync.Mutex
	var starts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		starts = append(starts, r.Header.Get("X-Agent-Start-Time"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"active"}`))
	}))
	defer srv.Close()

	const start = "1734055200000000000"
	client := srv.Client()
	for range 2 {
		status, err := pollOnce(context.Background(), client, srv.URL, "node-token", start)
		if err != nil || status != "active" {
			t.Fatalf("pollOnce = %q, %v", status, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 2 || starts[0] != start || starts[1] != start {
		t.Fatalf("X-Agent-Start-Time headers = %q, want two %q values", starts, start)
	}
}
