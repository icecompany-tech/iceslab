package observations

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/observations/sqlcgen"
)

// Tx keeps the observation writes and subscriber effects in the caller's transaction.
type Tx = pgx.Tx

func readWindow(ctx context.Context, tx Tx, user uuid.UUID, since time.Time) (int64, bool, error) {
	row, err := sqlcgen.New(tx).ObservationWindow(ctx, sqlcgen.ObservationWindowParams{UserID: user, Since: since})
	if err != nil {
		return 0, false, fmt.Errorf("read observation window: %w", err)
	}
	return row.Total, row.Acted, nil
}

func annotate(ctx context.Context, tx Tx, sample ChangedSample, d Decision) (int64, error) {
	n, err := sqlcgen.New(tx).AnnotateObservation(ctx, sqlcgen.AnnotateObservationParams{
		NodeID: sample.NodeID, SampleID: sample.SampleID, UserID: sample.UserID,
		Action: string(d.Action), Threshold: d.Threshold, Hours: d.WindowHours, Observed: d.ObservedCount,
	})
	if err != nil {
		return 0, fmt.Errorf("annotate observation: %w", err)
	}
	return n, nil
}
