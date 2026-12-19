package observations

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// CoverageKey is shared with the torrent observations read model.
func CoverageKey(nodeID uuid.UUID) string { return "torrent:coverage:" + nodeID.String() }

// SetCoverage publishes the short-lived reporting marker used by the operator
// view. A disabled/non-reporting node must remove its old marker.
func SetCoverage(ctx context.Context, cache *redis.Client, nodeID uuid.UUID, recording, reporting, complete bool) error {
	if cache == nil {
		return nil
	}
	key := CoverageKey(nodeID)
	if !recording || !reporting {
		if err := cache.Del(ctx, key).Err(); err != nil {
			return fmt.Errorf("clear torrent coverage: %w", err)
		}
		return nil
	}
	value := "1"
	if !complete {
		value = "partial"
	}
	if err := cache.Set(ctx, key, value, 90*time.Second).Err(); err != nil {
		return fmt.Errorf("set torrent coverage: %w", err)
	}
	return nil
}
