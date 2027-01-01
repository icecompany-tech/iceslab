package webhooks

import (
	"context"
	"fmt"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks/sqlcgen"
)

// nearLimitsDelivery is a durable, recipient-bound daily operator digest.
// A scheduler replay can compute a different text for the same recipient and day.
type nearLimitsDelivery struct {
	Text      string `json:"text"`
	Recipient string `json:"recipient" river:"unique"`
	Day       string `json:"day" river:"unique"`
}

func (nearLimitsDelivery) Kind() string { return "near_limits_digest" }

type nearLimitsWorker struct {
	river.WorkerDefaults[nearLimitsDelivery]
	chatID string
	chat   telegramSender
	pool   sqlcgen.DBTX
}

type telegramSender interface {
	SendDigest(context.Context, string) error
}

func (w *nearLimitsWorker) Work(ctx context.Context, j *river.Job[nearLimitsDelivery]) error {
	a := j.Args
	if a.Recipient == "" || a.Recipient != w.chatID || a.Text == "" {
		return nil
	}
	return w.deliver(ctx, j)
}

// EnqueueNearLimitsDigest preserves the first snapshot for a recipient and UTC
// day while River retains its job.
func (q *Queue) EnqueueNearLimitsDigest(ctx context.Context, text string, at time.Time) error {
	if q.chatID == "" || q.client == nil || text == "" {
		return nil
	}
	a := nearLimitsDelivery{Text: text, Recipient: q.chatID, Day: at.UTC().Format("2006-01-02")}
	// Old jobs hashed the text as well. Honor their existing rows during the
	// upgrade. For concurrent inserts by current producers, River's key is
	// the final arbiter even when both lookups return no rows.
	prior, err := q.client.JobList(ctx, river.NewJobListParams().
		Queues(queueName).Kinds(a.Kind()).States(append(rivertype.UniqueOptsByStateDefault(), rivertype.JobStateCancelled)...).First(1).
		Where("args->>'recipient' = @recipient AND args->>'day' = @day",
			river.NamedArgs{"recipient": a.Recipient, "day": a.Day}))
	if err != nil {
		return fmt.Errorf("look up existing near-limits digest: %w", err)
	}
	if len(prior.Jobs) != 0 {
		return nil
	}
	_, err = q.client.Insert(ctx, a, &river.InsertOpts{Queue: queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}})
	if err != nil {
		return fmt.Errorf("enqueue near-limits digest: %w", err)
	}
	return nil
}
