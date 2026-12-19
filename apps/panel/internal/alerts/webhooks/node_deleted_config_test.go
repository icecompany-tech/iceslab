package webhooks

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestNodeDeletedNotificationConfiguration(t *testing.T) {
	var sink receivers
	srv := httptest.NewServer(&sink)
	defer srv.Close()
	job := &river.Job[nodeDeletedDelivery]{Args: nodeDeletedDelivery{nodeDeletedData: nodeDeletedData{NodeID: uuid.New()}, Recipient: webhook.DestinationID(srv.URL), SignatureRequired: true}}
	for _, hooks := range []*webhook.Sender{webhook.New([]string{srv.URL}, ""), webhook.New(nil, "delete-secret")} {
		worker := nodeDeletedWorker{hooks: hooks}
		var snooze *rivertype.JobSnoozeError
		if err := worker.Work(t.Context(), job); !errors.As(err, &snooze) {
			t.Fatalf("expected snooze, got %v", err)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.all) != 0 {
		t.Fatalf("unexpected deliveries=%d", len(sink.all))
	}
}
