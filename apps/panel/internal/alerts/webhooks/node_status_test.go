package webhooks

import (
	"github.com/riverqueue/river"
	"testing"
)

func TestNodeAlertBoundToRecipient(t *testing.T) {
	w := nodeStatusWorker{chatID: "current"}
	for _, v := range []nodeStatusDelivery{
		{Telegram: true, Recipient: "former", nodeStatusData: nodeStatusData{From: "online", To: "unreachable"}},
		{Telegram: true, Recipient: "", nodeStatusData: nodeStatusData{From: "online", To: "degraded"}},
		{Telegram: true, Recipient: "current", nodeStatusData: nodeStatusData{From: "unknown", To: "online"}},
	} {
		if err := w.Work(t.Context(), &river.Job[nodeStatusDelivery]{Args: v}); err != nil {
			t.Fatal(err)
		}
	}
}
