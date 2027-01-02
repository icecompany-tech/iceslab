// Package recipes contains the operator-owned recipe persistence slice.
package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/recipes/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Recipe struct {
	ID                   string
	Body                 json.RawMessage
	SourceURL            *string
	CreatedAt, UpdatedAt time.Time
}
type Store struct {
	db    *pgxpool.Pool
	cache *sourceCache
}

const builtinSourceURL = "https://raw.githubusercontent.com/icecompany-tech/iceslab-recipes/main/index.json"

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db, cache: newSourceCache(nil)} }

func (s *Store) Sources(ctx context.Context) ([]Source, error) {
	raw, err := appsettings.New(s.db).RecipeSources(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return []Source{{ID: "builtin", Name: "builtin", URL: builtinSourceURL, Enabled: true, Trusted: true}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read recipe sources: %w", err)
	}
	var out []Source
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode recipe sources: %w", err)
	}
	return out, nil
}

func (s *Store) saveSources(ctx context.Context, rows []Source) error {
	b, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode recipe sources: %w", err)
	}
	if err := appsettings.New(s.db).SaveRecipeSources(ctx, b); err != nil {
		return fmt.Errorf("save recipe sources: %w", err)
	}
	return nil
}

func (s *Store) ListMine(ctx context.Context) ([]Recipe, error) {
	rows, err := sqlcgen.New(s.db).ListMine(ctx)
	if err != nil {
		return nil, fmt.Errorf("list operator recipes: %w", err)
	}
	out := make([]Recipe, 0, len(rows))
	for _, r := range rows {
		out = append(out, Recipe{ID: r.ID, Body: r.Recipe, SourceURL: r.SourceUrl, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
	}
	return out, nil
}

func (s *Store) SaveMine(ctx context.Context, recipe RegistryRecipe, sourceURL *string) (Recipe, error) {
	id, ok := recipe["id"].(string)
	if !ok || id == "" {
		return Recipe{}, fmt.Errorf("recipe id is required")
	}
	body, err := json.Marshal(recipe)
	if err != nil {
		return Recipe{}, fmt.Errorf("encode recipe: %w", err)
	}
	var out Recipe
	row, err := sqlcgen.New(s.db).SaveMine(ctx, sqlcgen.SaveMineParams{ID: id, Recipe: body, SourceUrl: sourceURL})
	if err != nil {
		return Recipe{}, fmt.Errorf("save operator recipe: %w", err)
	}
	out = Recipe{ID: row.ID, Body: row.Recipe, SourceURL: row.SourceUrl, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	return out, nil
}

func (s *Store) DeleteMine(ctx context.Context, id string) (bool, error) {
	r, err := sqlcgen.New(s.db).DeleteMine(ctx, id)
	if err != nil {
		return false, fmt.Errorf("delete operator recipe: %w", err)
	}
	return r == 1, nil
}

func (s *Store) Hidden(ctx context.Context) ([]string, error) {
	rows, err := sqlcgen.New(s.db).Hidden(ctx)
	if err != nil {
		return nil, fmt.Errorf("read hidden recipes: %w", err)
	}
	return rows, nil
}

func (s *Store) SetHidden(ctx context.Context, ids []string) ([]string, error) {
	filtered := make([]string, 0, len(ids))
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		known := pinnedRecipeIDs()
		rows, err := q.ListMine(ctx)
		if err != nil {
			return fmt.Errorf("read operator recipe ids: %w", err)
		}
		for _, row := range rows {
			known[row.ID] = struct{}{}
		}
		if err := q.ClearHidden(ctx); err != nil {
			return fmt.Errorf("clear hidden recipes: %w", err)
		}
		for _, id := range ids {
			if _, ok := known[id]; !ok {
				continue
			}
			if err := q.InsertHidden(ctx, id); err != nil {
				return fmt.Errorf("save hidden recipe: %w", err)
			}
			filtered = append(filtered, id)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("set hidden recipes transaction: %w", err)
	}
	return filtered, nil
}
