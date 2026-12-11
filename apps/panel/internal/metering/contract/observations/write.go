package observations

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

// SaveSamples inserts observations once and raises an existing attempt count
// on retry. It returns the rows whose durable value changed.
func SaveSamples(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID, samples []Sample) (int64, error) {
	if len(samples) == 0 {
		return 0, nil
	}
	const q = `
WITH input(node_id,sample_id,user_id,at,attempts) AS (SELECT * FROM UNNEST($1::uuid[],$2::text[],$3::uuid[],$4::timestamptz[],$5::int4[]))
INSERT INTO torrent_samples(node_id,sample_id,user_id,at,attempts)
SELECT node_id,sample_id,user_id,at,attempts FROM input
ON CONFLICT (node_id,sample_id) DO UPDATE
SET attempts=EXCLUDED.attempts
WHERE torrent_samples.user_id=EXCLUDED.user_id
  AND torrent_samples.at=EXCLUDED.at
  AND torrent_samples.attempts < EXCLUDED.attempts`
	nodes := make([]uuid.UUID, len(samples))
	ids := make([]string, len(samples))
	users := make([]uuid.UUID, len(samples))
	ats := make([]time.Time, len(samples))
	counts := make([]int32, len(samples))
	for i, s := range samples {
		if len(s.ID) != 32 || s.UserID == uuid.Nil || s.Attempts < 1 {
			return 0, fmt.Errorf("invalid torrent sample at index %d", i)
		}
		nodes[i], ids[i], users[i], ats[i], counts[i] = nodeID, s.ID, s.UserID, s.At.UTC(), s.Attempts
	}
	tag, err := tx.Exec(ctx, q, nodes, ids, users, ats, counts)
	if err != nil {
		return 0, fmt.Errorf("save torrent observations: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Prune removes observations older than the policy retention boundary.
func Prune(ctx context.Context, tx pgx.Tx, before time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM torrent_samples WHERE at < $1`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune torrent observations: %w", err)
	}
	return tag.RowsAffected(), nil
}
