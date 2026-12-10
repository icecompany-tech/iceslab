package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
	"github.com/riverqueue/river"
)

func TestProfileUpdateSignedDelivery(t *testing.T) {
	var sink receivers
	server := httptest.NewServer(&sink)
	defer server.Close()
	id := uuid.New()
	key := "fixture-signature"
	w := profileUpdatedWorker{hooks: webhook.New([]string{server.URL}, key)}
	args := profileUpdatedDelivery{profileCreatedData: profileCreatedData{ProfileID: id}, Recipient: webhook.DestinationID(server.URL), SignatureRequired: true}
	if err := w.Work(t.Context(), &river.Job[profileUpdatedDelivery]{Args: args}); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.all) != 1 {
		t.Fatalf("got %d deliveries", len(sink.all))
	}
	c := sink.all[0]
	want := fmt.Sprintf(`{"event":"profile.updated","timestamp":%s,"data":{"profileId":"%s"}}`, c.stamp, id)
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = io.WriteString(mac, c.stamp+"."+want)
	if c.event != "profile.updated" || c.body != want || c.signature != hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("unexpected profile update payload or signature")
	}
}
