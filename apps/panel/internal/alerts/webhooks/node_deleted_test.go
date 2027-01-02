package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
	"github.com/riverqueue/river"
)

func TestNodeDeletedWorkerHTTP(t *testing.T) {
	var sink receivers
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad content type", http.StatusUnsupportedMediaType)
			return
		}
		sink.ServeHTTP(w, r)
	}))
	defer srv.Close()
	id := uuid.New()
	worker := nodeDeletedWorker{hooks: webhook.New([]string{srv.URL}, "delete-secret")}
	job := &river.Job[nodeDeletedDelivery]{Args: nodeDeletedDelivery{nodeDeletedData: nodeDeletedData{NodeID: id}, Recipient: webhook.DestinationID(srv.URL), SignatureRequired: true}}
	if err := worker.Work(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.all) != 1 {
		t.Fatalf("deliveries=%d", len(sink.all))
	}
	r := sink.all[0]
	if r.event != "node.deleted" {
		t.Fatalf("event=%q", r.event)
	}
	if r.signature == "" || r.stamp == "" {
		t.Fatal("missing signature metadata")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(r.body), &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 3 {
		t.Fatalf("envelope fields=%d", len(body))
	}
	data, ok := body["data"].(map[string]any)
	if !ok || data["nodeId"] != id.String() {
		t.Fatalf("data=%v", body["data"])
	}
	if len(data) != 1 {
		t.Fatalf("data fields=%d", len(data))
	}
	if body["event"] != "node.deleted" || body["timestamp"] != float64(parseStamp(t, r.stamp)) {
		t.Fatalf("envelope=%v", body)
	}
	mac := hmac.New(sha256.New, []byte("delete-secret"))
	_, _ = mac.Write([]byte(r.stamp + "." + r.body))
	if !hmac.Equal([]byte(r.signature), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		t.Fatal("bad signature")
	}
}

func parseStamp(t *testing.T, s string) int64 {
	t.Helper()
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
