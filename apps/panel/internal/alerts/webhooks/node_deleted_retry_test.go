package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
	"github.com/riverqueue/river"
)

func TestNodeDeletedWorkerRetries503AndKeepsSignature(t *testing.T) {
	const secret = "node-deleted-retry-secret"
	id := uuid.New()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Iceslab-Event") != "node.deleted" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected webhook headers")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read webhook body: %v", err)
		}
		stamp := r.Header.Get("X-Iceslab-Timestamp")
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(stamp + "."))
		_, _ = mac.Write(body)
		if !hmac.Equal([]byte(r.Header.Get("X-Iceslab-Signature")), []byte(hex.EncodeToString(mac.Sum(nil)))) {
			t.Errorf("invalid node.deleted signature")
		}
		var envelope struct {
			Event string `json:"event"`
			Data  struct {
				NodeID uuid.UUID `json:"nodeId"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil || envelope.Event != "node.deleted" || envelope.Data.NodeID != id {
			t.Errorf("invalid node.deleted body")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	worker := nodeDeletedWorker{hooks: webhook.New([]string{server.URL}, secret)}
	job := &river.Job[nodeDeletedDelivery]{Args: nodeDeletedDelivery{nodeDeletedData: nodeDeletedData{NodeID: id}, Recipient: webhook.DestinationID(server.URL), SignatureRequired: true}}
	if err := worker.Work(context.Background(), job); err == nil {
		t.Fatal("first 503 delivery unexpectedly succeeded")
	}
	if err := worker.Work(context.Background(), job); err != nil {
		t.Fatalf("retry delivery failed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("delivery attempts=%d, want 2", got)
	}
}
