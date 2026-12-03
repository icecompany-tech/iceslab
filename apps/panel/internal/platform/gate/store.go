package gate

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// storeTimeout is how long a gate waits for Redis (Bk-2), the old session check's
// wait (auth/revoked-tokens.ts:26).
const storeTimeout = 2 * time.Second

// limitScript is the plugin's own (store/RedisStore.js) with continueExceeding and
// exponentialBackoff off, as the old backend runs it, so both sides count alike.
const limitScript = `
local key = KEYS[1]
local timeWindow = tonumber(ARGV[1])
local current = redis.call('INCR', key)
if current == 1 then
  redis.call('PEXPIRE', key, timeWindow)
else
  timeWindow = redis.call('PTTL', key)
end
return {current, timeWindow}
`

// Store is the gates' Redis.
type Store struct {
	client *redis.Client
	limit  *redis.Script
}

// NewStore wraps a client.
func NewStore(client *redis.Client) *Store {
	return &Store{client: client, limit: redis.NewScript(limitScript)}
}

// Banned reads a ban.
func (s *Store) Banned(ctx context.Context, ip string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	n, err := s.client.Exists(ctx, BanKey(ip)).Result()
	if err != nil {
		return false, fmt.Errorf("read ban: %w", err)
	}
	return n == 1, nil
}

// Ban sets a ban and says whether this was the first hit, the one that alerts.
func (s *Store) Ban(ctx context.Context, ip string, ttl time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	err := s.client.SetArgs(ctx, BanKey(ip), "1", redis.SetArgs{Mode: "NX", TTL: ttl}).Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("set ban: %w", err)
	}
	return true, nil
}

// CountRequest counts one request against the address's budget.
func (s *Store) CountRequest(ctx context.Context, ip string) (LimitVerdict, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	res, err := s.limit.Run(ctx, s.client, []string{LimitKey(ip)}, limitWindow.Milliseconds()).Int64Slice()
	if err != nil {
		return LimitVerdict{}, fmt.Errorf("count request: %w", err)
	}
	if len(res) != 2 {
		return LimitVerdict{}, fmt.Errorf("count request: %d values from the script", len(res))
	}
	return verdict(res[0], time.Duration(res[1])*time.Millisecond), nil
}
