package observations

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type ProcessPolicy struct {
	Action      Action
	Threshold   int64
	WindowHours int32
}

type ProcessResult struct {
	ChangedRows int64
	Decisions   map[uuid.UUID]Decision
}

// Process filters by reach, persists idempotently, then evaluates each changed
// user inside the same transaction. The caller owns status updates and events;
// this function never performs side effects outside the supplied transaction.
func Process(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, samples []Sample, allowed map[uuid.UUID]bool, policy ProcessPolicy, now time.Time) (ProcessResult, error) {
	filtered := FilterReach(samples, allowed)
	changed, err := SaveSamples(ctx, tx, nodeID, filtered)
	if err != nil {
		return ProcessResult{}, err
	}
	result := ProcessResult{ChangedRows: changed, Decisions: make(map[uuid.UUID]Decision)}
	if changed == 0 || policy.Threshold <= 0 || policy.Action == ActionRecord {
		return result, nil
	}
	seen := make(map[uuid.UUID]struct{}, len(filtered))
	since := now.UTC().Add(-time.Duration(policy.WindowHours) * time.Hour)
	for _, sample := range filtered {
		if _, ok := seen[sample.UserID]; ok {
			continue
		}
		seen[sample.UserID] = struct{}{}
		var count int64
		var acted bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(attempts),0), COALESCE(bool_or(action <> 'record'),false) FROM torrent_samples WHERE user_id=$1 AND at >= $2`, sample.UserID, since).Scan(&count, &acted); err != nil {
			return ProcessResult{}, fmt.Errorf("read torrent threshold for %s: %w", sample.UserID, err)
		}
		result.Decisions[sample.UserID] = Decide(policy.Action, count, policy.Threshold, policy.WindowHours, acted)
	}
	return result, nil
}
