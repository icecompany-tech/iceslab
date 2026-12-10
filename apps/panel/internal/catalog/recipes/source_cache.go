package recipes

import (
	"context"
	"sync"
	"time"
)

const (
	recipeSourceFreshTTL = 5 * time.Minute
	recipeSourceStaleTTL = 6 * time.Hour
)

type sourceCacheEntry struct {
	recipes  []RegistryRecipe
	fetched  time.Time
	problems []string
	failed   bool
}

type sourceCache struct {
	mu      sync.Mutex
	entries map[string]sourceCacheEntry
	now     func() time.Time
	fetch   func(context.Context, string) ([]RegistryRecipe, error)
}

func newSourceCache(now func() time.Time) *sourceCache {
	if now == nil { now = time.Now }
	return &sourceCache{entries: make(map[string]sourceCacheEntry), now: now, fetch: fetchRecipeSource}
}

func cloneRecipes(in []RegistryRecipe) []RegistryRecipe {
	out := make([]RegistryRecipe, len(in))
	copy(out, in)
	return out
}

func (c *sourceCache) get(ctx context.Context, source string) sourceCacheEntry {
	now := c.now()
	c.mu.Lock()
	entry, ok := c.entries[source]
	c.mu.Unlock()
	if ok && !entry.fetched.IsZero() && now.Sub(entry.fetched) < recipeSourceFreshTTL && !entry.failed {
		entry.recipes = cloneRecipes(entry.recipes)
		return entry
	}
	recipes, err := c.fetch(ctx, source)
	if err == nil {
		entry = sourceCacheEntry{recipes: cloneRecipes(recipes), fetched: now, problems: nil}
		c.mu.Lock(); c.entries[source] = entry; c.mu.Unlock()
		return entry
	}
	if ok && !entry.fetched.IsZero() && now.Sub(entry.fetched) < recipeSourceStaleTTL {
		entry.failed = true
		entry.problems = []string{err.Error()}
		return entry
	}
	return sourceCacheEntry{fetched: now, failed: true, problems: []string{err.Error()}}
}

func (c *sourceCache) bust(source string) {
	c.mu.Lock()
	delete(c.entries, source)
	c.mu.Unlock()
}
