package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

type deleteInput struct {
	ID string `path:"id"`
}
type hiddenInput struct {
	Body struct {
		IDs []string `json:"ids"`
	}
}
type hiddenOutput struct {
	Body struct {
		Hidden []string `json:"hidden"`
	}
}
type sourceCreateInput struct {
	Body struct {
		Name    string `json:"name"`
		URL     string `json:"url"`
		Enabled *bool  `json:"enabled,omitempty"`
	}
}
type sourcePatchInput struct {
	Path struct {
		ID string `path:"id"`
	}
	Body struct {
		Name    *string `json:"name,omitempty"`
		URL     *string `json:"url,omitempty"`
		Enabled *bool   `json:"enabled,omitempty"`
	}
}
type sourcesOutput struct {
	Body struct {
		Sources []Source `json:"sources"`
	}
}
type importInput struct {
	Body struct {
		URL  string `json:"url,omitempty"`
		JSON string `json:"json,omitempty"`
		Save bool   `json:"save,omitempty"`
	}
}
type importOutput struct {
	Body struct {
		Recipes []RegistryRecipe `json:"recipes"`
		Saved   *Recipe          `json:"saved"`
	}
}

type registryInput struct {
	Query struct {
		Protocol string `query:"protocol"`
		Region   string `query:"region"`
	}
}
type registryOutput struct{ Body Registry }

func fetchRecipeSource(ctx context.Context, raw string) ([]RegistryRecipe, error) {
	initial, err := validateRecipeSourceURL(raw)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return http.ErrUseLastResponse
		}
		u, e := validateRecipeSourceURL(req.URL.String())
		if e != nil {
			return e
		}
		if e = validateSourceHost(req.Context(), u.Hostname()); e != nil {
			return e
		}
		return nil
	}}
	if err := validateSourceHost(ctx, initial.Hostname()); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, initial.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build source request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch recipe source: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("recipe source returned HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxRecipeSourceBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read recipe source: %w", err)
	}
	if int64(len(b)) > maxRecipeSourceBytes {
		return nil, fmt.Errorf("recipe source exceeds %d bytes", maxRecipeSourceBytes)
	}
	var recipes []RegistryRecipe
	if err := json.Unmarshal(b, &recipes); err != nil {
		var envelope struct {
			Recipes []RegistryRecipe `json:"recipes"`
		}
		if e := json.Unmarshal(b, &envelope); e != nil {
			return nil, fmt.Errorf("decode recipe source: %w", err)
		}
		recipes = envelope.Recipes
	}
	return recipes, nil
}

func RegisterReads(api huma.API, s *Store) {
	huma.Register(api, huma.Operation{OperationID: "getRecipeRegistry", Method: http.MethodGet, Path: "/api/recipes/registry"}, func(ctx context.Context, in *registryInput) (*registryOutput, error) {
		r, err := s.Registry(ctx, in.Query.Protocol, in.Query.Region)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &registryOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "listRecipeSources", Method: http.MethodGet, Path: "/api/recipes/sources"}, func(ctx context.Context, _ *struct{}) (*sourcesOutput, error) {
		rows, err := s.Sources(ctx)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &sourcesOutput{Body: struct {
			Sources []Source `json:"sources"`
		}{Sources: rows}}, nil
	})
}

func RegisterProfileRecipe(api huma.API, reader profileRecipeReader) {
	type in struct {
		ID string `path:"id"`
	}
	type out struct{ Body RegistryRecipe }
	huma.Register(api, huma.Operation{OperationID: "getProfileRecipe", Method: http.MethodGet, Path: "/api/profiles/{id}/recipe"}, func(ctx context.Context, in *in) (*out, error) {
		recipe, found, err := (&Store{}).ProfileRecipe(ctx, reader, in.ID)
		if err != nil {
			if errors.Is(err, ErrInvalidProfileID) {
				return nil, huma.Error400BadRequest("invalid profile id")
			}
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		if !found {
			return nil, huma.Error404NotFound("NOT_FOUND")
		}
		return &out{Body: recipe}, nil
	})
}

// RegisterWrites adds the two persistence mutations. Authentication and the
// recipes scope are supplied by the enclosing API middleware.
func RegisterWrites(api huma.API, s *Store) {
	huma.Register(api, huma.Operation{OperationID: "importRecipes", Method: http.MethodPost, Path: "/api/recipes/import"}, func(ctx context.Context, in *importInput) (*importOutput, error) {
		var rows []RegistryRecipe
		var sourceURL *string
		if strings.TrimSpace(in.Body.URL) != "" {
			u := strings.TrimSpace(in.Body.URL)
			fetched, err := fetchRecipeSource(ctx, u)
			if err != nil {
				return nil, huma.Error400BadRequest(err.Error())
			}
			rows = fetched
			sourceURL = &u
		} else if strings.TrimSpace(in.Body.JSON) != "" {
			var payload any
			if err := json.Unmarshal([]byte(in.Body.JSON), &payload); err != nil {
				return nil, huma.Error400BadRequest("the pasted text is not JSON")
			}
			rows = recipePayload(payload)
			if len(rows) == 0 {
				return nil, huma.Error400BadRequest("the JSON is neither a recipe nor a recipe registry")
			}
		} else {
			return nil, huma.Error400BadRequest("Provide a url or json to import")
		}
		valid := make([]RegistryRecipe, 0, len(rows))
		for _, r := range rows {
			if validateRegistryRecipe(r) == nil {
				valid = append(valid, r)
			}
		}
		if len(valid) == 0 {
			return nil, huma.Error400BadRequest("the registry holds no valid recipes")
		}
		if !in.Body.Save {
			return &importOutput{Body: struct {
				Recipes []RegistryRecipe `json:"recipes"`
				Saved   *Recipe          `json:"saved"`
			}{Recipes: valid}}, nil
		}
		if len(valid) != 1 {
			return nil, huma.Error400BadRequest("save keeps one recipe")
		}
		saved, err := s.SaveMine(ctx, valid[0], sourceURL)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &importOutput{Body: struct {
			Recipes []RegistryRecipe `json:"recipes"`
			Saved   *Recipe          `json:"saved"`
		}{Recipes: valid, Saved: &saved}}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "addRecipeSource", Method: http.MethodPost, Path: "/api/recipes/sources", DefaultStatus: http.StatusCreated}, func(ctx context.Context, in *sourceCreateInput) (*Source, error) {
		enabled := true
		if in.Body.Enabled != nil {
			enabled = *in.Body.Enabled
		}
		row, err := s.AddSource(ctx, in.Body.Name, in.Body.URL, enabled)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &row, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateRecipeSource", Method: http.MethodPatch, Path: "/api/recipes/sources/{id}"}, func(ctx context.Context, in *sourcePatchInput) (*Source, error) {
		row, ok, err := s.UpdateSource(ctx, in.Path.ID, in.Body.Name, in.Body.URL, in.Body.Enabled)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if !ok {
			return nil, huma.Error404NotFound("NOT_FOUND")
		}
		return &row, nil
	})
	huma.Register(api, huma.Operation{OperationID: "deleteRecipeSource", Method: http.MethodDelete, Path: "/api/recipes/sources/{id}", DefaultStatus: http.StatusNoContent}, func(ctx context.Context, in *deleteInput) (*struct{}, error) {
		ok, err := s.DeleteSource(ctx, in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		if !ok {
			return nil, huma.Error404NotFound("NOT_FOUND")
		}
		return &struct{}{}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "deleteMineRecipe", Method: http.MethodDelete, Path: "/api/recipes/mine/{id}", DefaultStatus: http.StatusNoContent}, func(ctx context.Context, in *deleteInput) (*struct{}, error) {
		id := in.ID
		if id == "" || len(id) > 64 {
			return nil, huma.Error400BadRequest("invalid recipe id")
		}
		ok, err := s.DeleteMine(ctx, id)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		if !ok {
			return nil, huma.Error404NotFound("RECIPE_NOT_FOUND")
		}
		return &struct{}{}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "replaceHiddenRecipes", Method: "PUT", Path: "/api/recipes/hidden"}, func(ctx context.Context, in *hiddenInput) (*hiddenOutput, error) {
		if len(in.Body.IDs) > 1000 {
			return nil, huma.Error400BadRequest("invalid hidden recipe ids")
		}
		seen := map[string]bool{}
		ids := make([]string, 0, len(in.Body.IDs))
		for _, raw := range in.Body.IDs {
			id := raw
			if id == "" || len(id) > 64 || seen[id] {
				return nil, huma.Error400BadRequest("invalid hidden recipe ids")
			}
			seen[id] = true
			ids = append(ids, id)
		}
		filtered, err := s.SetHidden(ctx, ids)
		if err != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &hiddenOutput{Body: struct {
			Hidden []string `json:"hidden"`
		}{Hidden: filtered}}, nil
	})
}

func recipePayload(payload any) []RegistryRecipe {
	switch v := payload.(type) {
	case []any:
		out := make([]RegistryRecipe, 0, len(v))
		for _, item := range v {
			if r, ok := item.(map[string]any); ok {
				out = append(out, r)
			}
		}
		return out
	case map[string]any:
		if items, ok := v["recipes"].([]any); ok {
			return recipePayload(items)
		}
		return []RegistryRecipe{v}
	default:
		return nil
	}
}
