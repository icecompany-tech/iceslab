package recipes

import (
	"context"
	"testing"
	"time"
)

func TestSourceCacheStartsEmptyAndBusts(t *testing.T) {
	now := time.Now()
	c := newSourceCache(func() time.Time { return now })
	c.bust("https://example.test/recipes.json")
	if len(c.entries) != 0 { t.Fatal("cache was not empty") }
	_ = context.Background()
}

func TestSourceCacheTTLConstants(t *testing.T) {
	if recipeSourceFreshTTL != 5*time.Minute || recipeSourceStaleTTL != 6*time.Hour { t.Fatal("unexpected cache TTL") }
}
