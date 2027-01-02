package rulesets

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRuleSetRevisionAndRefresh(t *testing.T) {
	dsn := os.Getenv("PANEL_RULESET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated database with River migrations")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewStore(pool)
	in := Input{Name: strings.Repeat("я", 64) + uuid.NewString(), Kind: "domain", Source: "manual", Entries: []string{"one.invalid"}, RefreshHours: 24}
	created, err := store.Save(ctx, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	id := created.ID
	defer pool.Exec(ctx, "DELETE FROM geo_sets WHERE id=$1", id)
	defer pool.Exec(ctx, "DELETE FROM panel.river_job WHERE kind='geo_fetch' AND args->>'setId'=$1", id.String())
	if created.Revision != 1 || created.Kind != in.Kind || created.Name != in.Name || created.Source != in.Source || created.Count != 1 {
		t.Fatalf("create: %+v", created)
	}
	key := func() string {
		t.Helper()
		var name string
		if err := pool.QueryRow(ctx, "SELECT name FROM geo_sets WHERE id=$1", id).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}
	original := key()
	if len(original) != 29 || !strings.HasPrefix(original, "rs-") {
		t.Fatal("invalid rule reference")
	}
	in.Name = "renamed-" + uuid.NewString()
	in.ExpectedRevision = &created.Revision
	in.Entries = []string{"two.invalid"}
	saved, err := store.Save(ctx, &id, in)
	if err != nil || saved.Revision != 2 || saved.Name != in.Name || key() != original {
		t.Fatalf("update: %+v %v", saved, err)
	}
	in.Entries = []string{"stale.invalid"}
	if _, err = store.Save(ctx, &id, in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale revision: %v", err)
	}
	rows, err := store.List(ctx)
	if err != nil || !slices.ContainsFunc(rows, func(r RuleSet) bool {
		return r.ID == id && r.Revision == 2 && slices.Equal(r.Entries, []string{"two.invalid"})
	}) {
		t.Fatalf("list after stale edit: %v", err)
	}
	if err = store.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Refresh(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("refresh after deletion: %v", err)
	}
	var jobs int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='geo_fetch' AND args->>'setId'=$1", id.String()).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("queued after deletion: %d %v", jobs, err)
	}
}
