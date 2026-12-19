package appsettings

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings/sqlcgen"
)

type store struct{ queries *sqlcgen.Queries }

// New reads settings through the supplied pool or transaction.
func New(db sqlcgen.DBTX) *Settings { return &Settings{store: &store{queries: sqlcgen.New(db)}} }

func (s *store) publicValues(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := s.queries.PublicSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read public panel settings: %w", err)
	}
	out := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		out[row.Key] = row.Value
	}
	return out, nil
}

func (s *Settings) AllValues(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := s.store.queries.AllSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("read operator settings: %w", err)
	}
	out := make(map[string]json.RawMessage, len(rows))
	for _, r := range rows {
		out[r.Key] = r.Value
	}
	return out, nil
}

// Save applies a validated request in schema order. All callers acquire the same
// key order. ON CONFLICT also waits for an external editor creating a missing row.
func Save(ctx context.Context, pool *pgxpool.Pool, edits []Edit, record func(context.Context, pgx.Tx, []string) error) error {
	if len(edits) == 0 {
		return nil
	}
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		changed := make([]string, 0, len(edits))
		for _, edit := range edits {
			created, err := q.CreateSetting(ctx, sqlcgen.CreateSettingParams{Key: edit.Key, Value: edit.Value, IsPublic: edit.Key == "brandName"})
			if err != nil {
				return fmt.Errorf("create setting: %w", err)
			}
			if created != 0 {
				changed = append(changed, edit.Key)
				continue
			}
			diff, err := q.SettingChanged(ctx, sqlcgen.SettingChangedParams{Key: edit.Key, Value: edit.Value})
			if err != nil {
				return fmt.Errorf("lock saved setting: %w", err)
			}
			if diff {
				changed = append(changed, edit.Key)
			}
			if err := q.SaveExistingSetting(ctx, sqlcgen.SaveExistingSettingParams{Key: edit.Key, Value: edit.Value}); err != nil {
				return fmt.Errorf("update saved setting: %w", err)
			}
		}
		if len(changed) == 0 {
			return nil
		}
		if err := record(ctx, tx, changed); err != nil {
			return fmt.Errorf("record changed settings: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save operator settings: %w", err)
	}
	return nil
}

func (s *store) value(ctx context.Context, key string) ([]byte, error) {
	rows, err := s.queries.SettingValue(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("setting %s: %w", key, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func (s *Settings) RecipeSources(ctx context.Context) ([]byte, error) {
	data, err := s.store.queries.RecipeSources(ctx)
	if err != nil {
		return nil, fmt.Errorf("read recipe sources: %w", err)
	}
	return data, nil
}
func (s *Settings) SaveRecipeSources(ctx context.Context, data []byte) error {
	if err := s.store.queries.SaveRecipeSources(ctx, data); err != nil {
		return fmt.Errorf("save recipe sources: %w", err)
	}
	return nil
}
