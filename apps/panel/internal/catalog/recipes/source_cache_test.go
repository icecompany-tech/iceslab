package recipes

import (
	"context"
	"fmt"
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

func TestSourceCacheFreshAndStaleFallback(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	c := newSourceCache(func() time.Time { return now })
	c.fetch = func(context.Context, string) ([]RegistryRecipe, error) { return []RegistryRecipe{{"id":"x"}}, nil }
	first := c.get(context.Background(), "https://source.test/index.json")
	if first.failed || len(first.recipes) != 1 { t.Fatalf("first fetch: %+v", first) }
	c.fetch = func(context.Context, string) ([]RegistryRecipe, error) { return nil, fmt.Errorf("offline") }
	fresh := c.get(context.Background(), "https://source.test/index.json")
	if fresh.failed || len(fresh.recipes) != 1 { t.Fatalf("fresh cache was not used: %+v", fresh) }
	now = now.Add(recipeSourceFreshTTL + time.Second)
	stale := c.get(context.Background(), "https://source.test/index.json")
	if !stale.failed || len(stale.recipes) != 1 || len(stale.problems) != 1 { t.Fatalf("stale fallback: %+v", stale) }
}
