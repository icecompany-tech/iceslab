package webhooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
)

var errDigestUnknown = errors.New("daily digest delivery unconfirmed")
var errDigestStore = errors.New("daily digest receipt unavailable")

// No transaction spans the HTTP request. A crash between claim and final
// receipt is ambiguous even when the request never reached the recipient.
// River rescue or a different producer must not send a second copy.
func (w *nearLimitsWorker) deliver(ctx context.Context, j *river.Job[nearLimitsDelivery]) error {
	a := j.Args
	if _, err := time.Parse(time.DateOnly, a.Day); err != nil || j.JobRow == nil || j.ID <= 0 || j.Attempt < 1 || w.pool == nil || w.chat == nil {
		return fmt.Errorf("cancel invalid daily digest attempt: %w", river.JobCancel(errors.New("invalid daily digest attempt")))
	}
	queries := sqlcgen.New(w.pool)
	claimed, err := queries.ClaimNearLimitsReceipt(ctx, sqlcgen.ClaimNearLimitsReceiptParams{
		Recipient: a.Recipient, Day: a.Day, JobID: j.ID, Attempt: int32(j.Attempt),
	})
	if err != nil {
		return fmt.Errorf("claim daily digest receipt: %w", errDigestStore)
	}
	if claimed == 0 {
		state, err := queries.ReadNearLimitsReceiptState(ctx, sqlcgen.ReadNearLimitsReceiptStateParams{Recipient: a.Recipient, Day: a.Day})
		if err != nil {
			return fmt.Errorf("read daily digest receipt: %w", errDigestStore)
		}
		if state == "confirmed" {
			return nil
		}
		if state == "sending" {
			// River rescued an interrupted attempt. A different job or a
			// concurrent invocation of the same attempt cannot finalize it.
			_, err = queries.MarkNearLimitsReceiptUnknown(ctx, sqlcgen.MarkNearLimitsReceiptUnknownParams{
				Recipient: a.Recipient, Day: a.Day, JobID: j.ID, Attempt: int32(j.Attempt),
			})
			if err != nil {
				return fmt.Errorf("mark daily digest receipt unknown: %w", errDigestStore)
			}
		}
		return fmt.Errorf("cancel ambiguous daily digest receipt: %w", river.JobCancel(errDigestUnknown))
	}
	sendErr := w.chat.SendDigest(ctx, a.Text)
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	state := "confirmed"
	if sendErr != nil && !errors.Is(sendErr, telegram.ErrDeliveryUnknown) {
		// The destination explicitly refused the request, or no connection
		// was established. Only this exact attempt may release the claim.
		deleted, err := queries.DeleteNearLimitsReceipt(final, sqlcgen.DeleteNearLimitsReceiptParams{
			Recipient: a.Recipient, Day: a.Day, JobID: j.ID, Attempt: int32(j.Attempt),
		})
		if err != nil || deleted != 1 {
			return fmt.Errorf("cancel failed daily digest receipt release: %w", river.JobCancel(errDigestUnknown))
		}
		return fmt.Errorf("deliver near-limits digest: %w", sendErr)
	}
	if sendErr != nil {
		state = "unknown"
	}
	updated, err := queries.FinalizeNearLimitsReceipt(final, sqlcgen.FinalizeNearLimitsReceiptParams{
		State: state, Recipient: a.Recipient, Day: a.Day, JobID: j.ID, Attempt: int32(j.Attempt),
	})
	if sendErr != nil || err != nil || updated != 1 {
		return fmt.Errorf("cancel failed daily digest receipt finalize: %w", river.JobCancel(errDigestUnknown))
	}
	return nil
}
