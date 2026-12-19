package observations

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/observations/sqlcgen"
)

// Sample is the durable subset of a node's torrent observation. Reach and
// policy decisions belong to the caller; this writer only provides the
// idempotent, transaction-bound persistence primitive.
type Sample struct {
	ID       string
	UserID   uuid.UUID
	At       time.Time
	Attempts int32
}

// ChangedSample identifies the durable observation row whose value changed
// during this attempt. It is used to attach the policy decision to the same
// row, matching the legacy TS writer's per-user sample marker.
type ChangedSample struct {
	NodeID   uuid.UUID
	SampleID string
	UserID   uuid.UUID
	At       time.Time
}

// SaveSamples inserts observations once and raises an existing attempt count
// on retry. It returns the rows whose durable value changed.
func SaveSamples(ctx context.Context, tx Tx, nodeID uuid.UUID, samples []Sample) (int64, error) {
	changed, err := SaveSamplesDetailed(ctx, tx, nodeID, samples)
	return int64(len(changed)), err
}

// SaveSamplesDetailed is SaveSamples with the changed rows returned. The
// returned slice is deterministic in input order and contains only inserts or
// conflict updates that raised attempts.
func SaveSamplesDetailed(ctx context.Context, tx Tx, nodeID uuid.UUID, samples []Sample) ([]ChangedSample, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	nodes := make([]uuid.UUID, len(samples))
	ids := make([]string, len(samples))
	users := make([]uuid.UUID, len(samples))
	ats := make([]time.Time, len(samples))
	counts := make([]int32, len(samples))
	for i, s := range samples {
		if len(s.ID) != 32 || s.UserID == uuid.Nil || s.Attempts < 1 {
			return nil, fmt.Errorf("invalid torrent sample at index %d", i)
		}
		nodes[i], ids[i], users[i], ats[i], counts[i] = nodeID, s.ID, s.UserID, s.At.UTC(), s.Attempts
	}
	rows, err := sqlcgen.New(tx).SaveObservationSamples(ctx, sqlcgen.SaveObservationSamplesParams{
		Nodes: nodes, Ids: ids, Users: users, Times: ats, Counts: counts,
	})
	if err != nil {
		return nil, fmt.Errorf("save torrent observations: %w", err)
	}
	changed := make([]ChangedSample, len(rows))
	for i, row := range rows {
		changed[i] = ChangedSample(row)
	}
	return changed, nil
}

// Prune removes observations older than the policy retention boundary.
func Prune(ctx context.Context, tx Tx, before time.Time) (int64, error) {
	n, err := sqlcgen.New(tx).PruneObservationSamples(ctx, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune torrent observations: %w", err)
	}
	return n, nil
}
