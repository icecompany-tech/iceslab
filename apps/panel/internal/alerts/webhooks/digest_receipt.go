package webhooks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/riverqueue/river"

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
		return river.JobCancel(errors.New("invalid daily digest attempt"))
	}
	command, err := w.pool.Exec(ctx, `INSERT INTO panel.near_limits_receipts (recipient,day,job_id,attempt,state)
 VALUES ($1,$2::text::date,$3,$4,'sending') ON CONFLICT (recipient,day) DO NOTHING`, a.Recipient, a.Day, j.ID, j.Attempt)
	if err != nil {
		return errDigestStore
	}
	if command.RowsAffected() == 0 {
		var state string
		err = w.pool.QueryRow(ctx, "SELECT state FROM panel.near_limits_receipts WHERE recipient=$1 AND day=$2::text::date", a.Recipient, a.Day).Scan(&state)
		if err != nil {
			return errDigestStore
		}
		if state == "confirmed" {
			return nil
		}
		if state == "sending" {
			// River rescued an interrupted attempt. A different job or a
			// concurrent invocation of the same attempt cannot finalize it.
			_, err = w.pool.Exec(ctx, `UPDATE panel.near_limits_receipts SET state='unknown',touched_at=clock_timestamp()
 WHERE recipient=$1 AND day=$2::text::date AND job_id=$3 AND attempt<$4 AND state='sending'`, a.Recipient, a.Day, j.ID, j.Attempt)
			if err != nil {
				return errDigestStore
			}
		}
		return river.JobCancel(errDigestUnknown)
	}
	sendErr := w.chat.SendDigest(ctx, a.Text)
	final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	state := "confirmed"
	if sendErr != nil && !errors.Is(sendErr, telegram.ErrDeliveryUnknown) {
		// The destination explicitly refused the request, or no connection
		// was established. Only this exact attempt may release the claim.
		command, err = w.pool.Exec(final, `DELETE FROM panel.near_limits_receipts WHERE recipient=$1 AND day=$2::text::date AND job_id=$3 AND attempt=$4 AND state='sending'`, a.Recipient, a.Day, j.ID, j.Attempt)
		if err != nil || command.RowsAffected() != 1 {
			return river.JobCancel(errDigestUnknown)
		}
		return fmt.Errorf("deliver near-limits digest: %w", sendErr)
	}
	if sendErr != nil {
		state = "unknown"
	}
	command, err = w.pool.Exec(final, `UPDATE panel.near_limits_receipts SET state=$5,touched_at=clock_timestamp()
 WHERE recipient=$1 AND day=$2::text::date AND job_id=$3 AND attempt=$4 AND state='sending'`, a.Recipient, a.Day, j.ID, j.Attempt, state)
	if sendErr != nil || err != nil || command.RowsAffected() != 1 {
		return river.JobCancel(errDigestUnknown)
	}
	return nil
}
