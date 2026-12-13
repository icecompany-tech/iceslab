package app

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const heartbeatStartTTL = 7 * 24 * time.Hour

var heartbeatStartPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

var errHeartbeatStartInput = errors.New("invalid heartbeat start marker")

// trackHeartbeatRestart remembers the agent process marker and calls enqueue
// only when the marker changes. Redis SET GET makes replacement and reading
// the previous marker one atomic operation. A failed enqueue restores the
// marker only if no newer heartbeat has won the key in the meantime.
func trackHeartbeatRestart(ctx context.Context, cache redis.Cmdable, nodeID uuid.UUID, startTime string, enqueue func(context.Context) error) error {
	if cache == nil || nodeID == uuid.Nil || startTime == "" || len(startTime) > 64 || !heartbeatStartPattern.MatchString(startTime) || enqueue == nil {
		return errHeartbeatStartInput
	}
	key := "node:" + nodeID.String() + ":agentStartTime"
	previous, err := cache.SetArgs(ctx, key, startTime, redis.SetArgs{TTL: heartbeatStartTTL, Get: true}).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remember heartbeat marker: %w", err)
	}
	if previous == startTime {
		return nil
	}
	if err := enqueue(ctx); err != nil {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if restoreErr := rollbackHeartbeatMarker(rollbackCtx, cache, key, startTime, previous); restoreErr != nil {
			return fmt.Errorf("enqueue heartbeat restart: %w (marker rollback failed)", err)
		}
		return fmt.Errorf("enqueue heartbeat restart: %w", err)
	}
	return nil
}

func rollbackHeartbeatMarker(ctx context.Context, cache redis.Cmdable, key, current, previous string) error {
	const script = `
local current = redis.call('GET', KEYS[1])
if current ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2], 'EX', ARGV[3])
return 1`
	_, err := cache.Eval(ctx, script, []string{key}, current, previous, int(heartbeatStartTTL/time.Second)).Result()
	if err != nil {
		return fmt.Errorf("restore heartbeat marker: %w", err)
	}
	return nil
}
