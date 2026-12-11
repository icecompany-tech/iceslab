package observations

import (
	"context"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Disabler is the Subscribers-owned status transition used by the observation
// transaction. Implementations must update the user and enqueue membership
// effects using the supplied transaction.
type Disabler interface {
	ApplyObservationDisable(context.Context, pgx.Tx, uuid.UUID) (bool, error)
}

// EffectResult contains the durable transition and the typed notification
// decisions. Notification delivery is deliberately left to the caller so it
// can use its own durable queue without breaking the observation transaction.
type EffectResult struct {
	Disabled []uuid.UUID
	Notify   []uuid.UUID
}

// ApplyEffects applies disable decisions in the caller's transaction and
// returns notify decisions as data. IDs are sorted to make retries and tests
// deterministic. A failed disable aborts the transaction through the caller.
func ApplyEffects(ctx context.Context, tx pgx.Tx, result ProcessResult, disabler Disabler) (EffectResult, error) {
	ids := make([]uuid.UUID, 0, len(result.Decisions))
	for id, decision := range result.Decisions {
		if decision.ShouldAnnotate {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	out := EffectResult{}
	for _, id := range ids {
		decision := result.Decisions[id]
		if sample, ok := result.Annotations[id]; ok {
			if tx == nil {
				return EffectResult{}, fmt.Errorf("annotate observation %s: missing transaction", id)
			}
			const q = `UPDATE torrent_samples
SET action=$4, policy_threshold=$5, policy_window_hours=$6, observed_count=$7
WHERE node_id=$1 AND sample_id=$2 AND user_id=$3`
			tag, err := tx.Exec(ctx, q, sample.NodeID, sample.SampleID, sample.UserID, string(decision.Action), decision.Threshold, decision.WindowHours, decision.ObservedCount)
			if err != nil {
				return EffectResult{}, fmt.Errorf("annotate observation %s: %w", id, err)
			}
			if tag.RowsAffected() != 1 {
				return EffectResult{}, fmt.Errorf("annotate observation %s: row not found", id)
			}
		}
		if decision.ShouldDisable {
			if disabler == nil {
				return EffectResult{}, fmt.Errorf("disable observation user %s: missing disabler", id)
			}
			changed, err := disabler.ApplyObservationDisable(ctx, tx, id)
			if err != nil {
				return EffectResult{}, fmt.Errorf("disable observation user %s: %w", id, err)
			}
			if changed {
				out.Disabled = append(out.Disabled, id)
			}
			continue
		}
		out.Notify = append(out.Notify, id)
	}
	return out, nil
}
