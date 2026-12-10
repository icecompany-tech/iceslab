// Package webhooks queues user events and the status alert to the
// operator's chat. Each destination has its own durable delivery and outcome.
package webhooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

const (
	queueName     = "notifications"
	updated       = "user.updated"
	created       = "user.created"
	deleted       = "user.deleted"
	statusChanged = "user.status-changed"
	trafficReset  = "user.traffic-reset"
)

// userDelivery contains the event fields and an opaque recipient key. Rebuild
// data using structs: jsonb in the queue does not preserve object key order.
type userDelivery struct {
	Event     string `json:"event"`
	Recipient string `json:"recipient"`
	Username  string `json:"username,omitempty"`
	// Absent on legacy jobs, whose original signing configuration is unknown.
	SignatureRequired *bool     `json:"signatureRequired,omitempty"`
	UserID            uuid.UUID `json:"userId"`
	Changes           []string  `json:"changes,omitempty"`
	From              string    `json:"from,omitempty"`
	To                string    `json:"to,omitempty"`
	PreviousUsedBytes *int64    `json:"previousUsedBytes,string,omitempty"`
}

func (userDelivery) Kind() string { return "user_notification" }

func telegramID(cfg settings.Notifications) string {
	if cfg.TelegramChat == "" || cfg.TelegramToken == "" {
		return ""
	}
	// A token or chat change invalidates an old delivery rather than sending it
	// under a different bot or to the new operator.
	sum := sha256.Sum256([]byte(cfg.TelegramToken + "\x00" + cfg.TelegramChat))
	return "telegram:" + hex.EncodeToString(sum[:])
}

type deliveryWorker struct {
	river.WorkerDefaults[userDelivery]
	hooks  *webhook.Sender
	chatID string
	chat   *telegram.Sender
}

func (w *deliveryWorker) Work(ctx context.Context, j *river.Job[userDelivery]) error {
	a := j.Args
	if a.Recipient != "" && a.Recipient == w.chatID {
		if a.Event != statusChanged || (a.To != "expired" && a.To != "limited") {
			return fmt.Errorf("invalid chat notification: %w", river.JobCancel(errors.New("unsupported event")))
		}
		icon := "\U0001F4CA"
		if a.To == "expired" {
			icon = "\u23F3"
		}
		text := fmt.Sprintf("%s *User %s*\nuserId: `%s`\nprevious: %s", icon, a.To, a.UserID, a.From)
		if err := w.chat.Send(ctx, text); err != nil {
			return fmt.Errorf("deliver operator status notification: %w", err)
		}
		return nil
	}
	requiresSignature := a.SignatureRequired == nil || *a.SignatureRequired
	if !w.hooks.Ready(a.Recipient, requiresSignature) {
		// Configuration may be incomplete during a rollout. Wait for both the
		// intended recipient and any required key without burning network retries.
		return fmt.Errorf("waiting for notification configuration: %w", river.JobSnooze(30*time.Second))
	}
	var data any
	switch a.Event {
	case created:
		data = struct {
			UserID   uuid.UUID `json:"userId"`
			Username string    `json:"username"`
		}{a.UserID, a.Username}
	case deleted:
		data = struct {
			UserID uuid.UUID `json:"userId"`
		}{a.UserID}
	case updated:
		data = struct {
			UserID  uuid.UUID `json:"userId"`
			Changes []string  `json:"changes"`
		}{a.UserID, a.Changes}
	case trafficReset:
		if a.PreviousUsedBytes == nil {
			return fmt.Errorf("invalid traffic reset notification: %w", river.JobCancel(errors.New("missing counter")))
		}
		data = struct {
			UserID            uuid.UUID `json:"userId"`
			PreviousUsedBytes int64     `json:"previousUsedBytes,string"`
		}{a.UserID, *a.PreviousUsedBytes}
	case statusChanged:
		data = struct {
			UserID uuid.UUID `json:"userId"`
			From   string    `json:"from"`
			To     string    `json:"to"`
		}{a.UserID, a.From, a.To}
	default:
		return fmt.Errorf("invalid webhook notification: %w", river.JobCancel(errors.New("unsupported event")))
	}
	if err := w.hooks.Send(ctx, a.Recipient, a.Event, time.Now(), data); err != nil {
		return fmt.Errorf("deliver user webhook: %w", err)
	}
	return nil
}
