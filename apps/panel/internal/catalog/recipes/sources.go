package recipes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Source struct {
	ID string `json:"id"`
	Name string `json:"name"`
	URL string `json:"url"`
	Enabled bool `json:"enabled"`
	Trusted bool `json:"trusted"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

const recipeSourcesSetting = "recipeSources"
const builtinSourceURL = "https://raw.githubusercontent.com/icecompany-tech/iceslab-recipes/main/index.json"

func (s *Store) Sources(ctx context.Context) ([]Source, error) {
	var raw []byte
	err := s.db.QueryRow(ctx, `SELECT value FROM app_settings WHERE key=$1`, recipeSourcesSetting).Scan(&raw)
	if err == pgx.ErrNoRows { return []Source{{ID:"builtin", Name:"builtin", URL:builtinSourceURL, Enabled:true, Trusted:true}}, nil }
	if err != nil { return nil, fmt.Errorf("read recipe sources: %w", err) }
	var out []Source; if err := json.Unmarshal(raw, &out); err != nil { return nil, fmt.Errorf("decode recipe sources: %w", err) }; return out, nil
}

func (s *Store) saveSources(ctx context.Context, rows []Source) error {
	b, err := json.Marshal(rows); if err != nil { return fmt.Errorf("encode recipe sources: %w", err) }
	_, err = s.db.Exec(ctx, `INSERT INTO app_settings(key,value,is_public,updated_at) VALUES($1,$2::jsonb,false,now()) ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value,updated_at=now()`, recipeSourcesSetting, b)
	if err != nil { return fmt.Errorf("save recipe sources: %w", err) }
	return nil
}

func (s *Store) AddSource(ctx context.Context, name, rawURL string, enabled bool) (Source, error) {
	name, rawURL = strings.TrimSpace(name), strings.TrimSpace(rawURL); if name == "" { return Source{}, fmt.Errorf("source name is required") }; if _, err := validateRecipeSourceURL(rawURL); err != nil { return Source{}, err }
	rows, err := s.Sources(ctx); if err != nil { return Source{}, err }; now := time.Now().UTC().Format(time.RFC3339Nano)
	created := Source{ID:uuid.NewString(),Name:name,URL:rawURL,Enabled:enabled,CreatedAt:now,UpdatedAt:now}; rows = append(rows, created); if err := s.saveSources(ctx, rows); err != nil { return Source{}, fmt.Errorf("save recipe source: %w", err) }; return created,nil
}

func (s *Store) UpdateSource(ctx context.Context, id string, name, rawURL *string, enabled *bool) (Source, bool, error) {
	rows, err := s.Sources(ctx); if err != nil { return Source{}, false, err }
	for i := range rows { row := &rows[i]; if row.ID != id { continue }; if row.Trusted { return Source{}, false, fmt.Errorf("builtin source cannot be edited") }; if name != nil { row.Name = strings.TrimSpace(*name); if row.Name == "" { return Source{}, false, fmt.Errorf("source name is required") } }; if rawURL != nil { if _, err := validateRecipeSourceURL(*rawURL); err != nil { return Source{}, false, err }; row.URL = strings.TrimSpace(*rawURL) }; if enabled != nil { row.Enabled = *enabled }; row.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano); if err := s.saveSources(ctx, rows); err != nil { return Source{}, false, err }; return *row,true,nil }
	return Source{}, false,nil
}

func (s *Store) DeleteSource(ctx context.Context, id string) (bool,error) {
	rows, err := s.Sources(ctx); if err != nil { return false,err }; out := rows[:0]; found := false
	for _, row := range rows { if row.ID == id { if row.Trusted { return false,fmt.Errorf("builtin source cannot be deleted") }; found=true; continue }; out=append(out,row) }
	if !found { return false,nil }; if err:=s.saveSources(ctx,out); err != nil{return false,err}; return true,nil
}
