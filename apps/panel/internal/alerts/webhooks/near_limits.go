package webhooks

import (
	"context"
	"fmt"
	"time"

	"github.com/riverqueue/river"
)

// nearLimitsDelivery is a durable, recipient-bound daily operator digest.
// The day is part of the unique arguments so retries cannot create duplicates.
type nearLimitsDelivery struct {
	Text      string `json:"text"`
	Recipient string `json:"recipient"`
	Day       string `json:"day"`
}

func (nearLimitsDelivery) Kind() string { return "near_limits_digest" }

type nearLimitsWorker struct {
	river.WorkerDefaults[nearLimitsDelivery]
	chatID string
	chat   telegramSender
}

type telegramSender interface {
	Send(context.Context, string) error
}

func (w *nearLimitsWorker) Work(ctx context.Context, j *river.Job[nearLimitsDelivery]) error {
	a := j.Args
	if a.Recipient == "" || a.Recipient != w.chatID || a.Text == "" {
		return nil
	}
	if err := w.chat.Send(ctx, a.Text); err != nil {
		return fmt.Errorf("deliver near-limits digest: %w", err)
	}
	return nil
}

// EnqueueNearLimitsDigest persists one digest for the configured Telegram
// recipient. It is intentionally idempotent for a UTC calendar day.
func (q *Queue) EnqueueNearLimitsDigest(ctx context.Context, text string, at time.Time) error {
	if q.chatID == "" || q.client == nil || text == "" {
		return nil
	}
	a := nearLimitsDelivery{Text: text, Recipient: q.chatID, Day: at.UTC().Format("2006-01-02")}
	_, err := q.client.Insert(ctx, a, &river.InsertOpts{Queue: queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}})
	if err != nil {
		return fmt.Errorf("enqueue near-limits digest: %w", err)
	}
	return nil
}
