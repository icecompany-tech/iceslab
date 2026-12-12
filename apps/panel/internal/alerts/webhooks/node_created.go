package webhooks

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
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

type nodeDeletedData struct {
	NodeID uuid.UUID `json:"nodeId"`
}
type nodeDeletedDelivery struct {
	nodeDeletedData
	Recipient         string `json:"recipient"`
	SignatureRequired bool   `json:"signatureRequired"`
}

func (nodeDeletedDelivery) Kind() string { return "node_deleted_notification" }

type nodeDeletedWorker struct {
	river.WorkerDefaults[nodeDeletedDelivery]
	hooks *webhook.Sender
}

func (w *nodeDeletedWorker) Work(ctx context.Context, j *river.Job[nodeDeletedDelivery]) error {
	a := j.Args
	return sendCreated(ctx, w.hooks, a.Recipient, a.SignatureRequired, "node.deleted", a.nodeDeletedData)
}

type nodeStatusData struct {
	NodeID uuid.UUID `json:"nodeId"`
	From   string    `json:"from"`
	To     string    `json:"to"`
}
type nodeStatusDelivery struct {
	nodeStatusData
	Recipient         string `json:"recipient"`
	SignatureRequired bool   `json:"signatureRequired"`
	Telegram          bool   `json:"telegram"`
}

func (nodeStatusDelivery) Kind() string { return "node_status_notification" }

type nodeStatusWorker struct {
	river.WorkerDefaults[nodeStatusDelivery]
	hooks  *webhook.Sender
	chat   *telegram.Sender
	chatID string
}

func (w *nodeStatusWorker) Work(ctx context.Context, j *river.Job[nodeStatusDelivery]) error {
	a := j.Args
	if a.Telegram {
		if a.From == "unknown" || a.Recipient == "" || a.Recipient != w.chatID {
			return nil
		}
		if err := w.chat.Send(ctx, fmt.Sprintf("Node status %s → %s (%s)", a.From, a.To, a.NodeID)); err != nil {
			return fmt.Errorf("deliver node status alert: %w", err)
		}
		return nil
	}
	return sendCreated(ctx, w.hooks, a.Recipient, a.SignatureRequired, "node.status-changed", a.nodeStatusData)
}

func (w *nodeCreatedWorker) Work(ctx context.Context, j *river.Job[nodeCreatedDelivery]) error {
	a := j.Args
	return sendCreated(ctx, w.hooks, a.Recipient, a.SignatureRequired, nodeCreatedEvent, a.nodeCreatedData)
}

func sendCreated(ctx context.Context, hooks *webhook.Sender, recipient string, signed bool, event string, data any) error {
	if !hooks.Ready(recipient, signed) {
		return fmt.Errorf("waiting for notification configuration: %w", river.JobSnooze(30*time.Second))
	}
	if err := hooks.Send(ctx, recipient, event, time.Now(), data); err != nil {
		return fmt.Errorf("deliver %s webhook: %w", event, err)
	}
	return nil
}
