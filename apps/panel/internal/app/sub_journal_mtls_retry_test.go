package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
)

func TestJournalQueueRunRetriesSameBatchOverMTLS(t *testing.T) {
	serverCfg, clientCfg := deviceTestCredentials(t)
	var mu sync.Mutex
	var firstBody []byte
	attempts := 0
	second := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != journal.Path || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read journal batch: %v", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var wire struct {
			Stream uuid.UUID `json:"stream"`
			Events []struct {
				Sequence int64 `json:"seq"`
			} `json:"events"`
		}
		if json.Unmarshal(body, &wire) != nil || wire.Stream == uuid.Nil || len(wire.Events) == 0 {
			t.Error("invalid journal batch")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		attempts++
		attempt := attempts
		if attempt == 1 {
			firstBody = append(firstBody[:0], body...)
		}
		mu.Unlock()
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		same := bytes.Equal(firstBody, body)
		mu.Unlock()
		if !same {
			t.Error("retry changed the unconfirmed journal batch")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"stream": wire.Stream, "through": wire.Events[len(wire.Events)-1].Sequence})
		if attempt == 2 {
			close(second)
		}
	}))
	tlsConfig, err := mtls.Server(serverCfg.CertFile, serverCfg.KeyFile, serverCfg.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	srv.TLS = tlsConfig
	srv.StartTLS()
	t.Cleanup(srv.Close)
	client, err := subClient(clientCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)

	q := journal.NewQueue(8)
	id := uuid.New()
	q.Record(id, "xray", "127.0.0.1", nil)
	q.Touch(id, strings.Repeat("a", 64), "synthetic")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx, client, srv.URL+journal.Path) }()
	select {
	case <-second:
	case <-time.After(8 * time.Second):
		t.Fatal("journal batch did not recover after 503")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		pending, dropped := q.Stats()
		if pending == 0 {
			if dropped != 0 {
				t.Fatalf("journal dropped=%d, want 0", dropped)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("journal pending=%d after ACK", pending)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if attempts != 2 {
		t.Fatalf("journal attempts=%d, want 2", attempts)
	}
}
