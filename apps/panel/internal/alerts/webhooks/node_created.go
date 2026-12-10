package webhooks

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

const nodeCreatedEvent = "node.created"

// Keep the bootstrap payload and the heartbeat secret outside the job contract.
type nodeCreatedData struct {
	NodeID   uuid.UUID `json:"nodeId"`
	NodeName string    `json:"nodeName"`
}

type nodeCreatedDelivery struct {
	nodeCreatedData
	Recipient         string `json:"recipient"`
	SignatureRequired bool   `json:"signatureRequired"`
}

func (nodeCreatedDelivery) Kind() string { return "node_created_notification" }

type nodeCreatedWorker struct {
	river.WorkerDefaults[nodeCreatedDelivery]
	hooks *webhook.Sender
}

func (w *nodeCreatedWorker) Work(ctx context.Context, j *river.Job[nodeCreatedDelivery]) error {
	a := j.Args
	if !w.hooks.Ready(a.Recipient, a.SignatureRequired) {
		return fmt.Errorf("waiting for notification configuration: %w", river.JobSnooze(30*time.Second))
	}
	if err := w.hooks.Send(ctx, a.Recipient, nodeCreatedEvent, time.Now(), a.nodeCreatedData); err != nil {
		return fmt.Errorf("deliver node creation webhook: %w", err)
	}
	return nil
}
