package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
)

type recipePath struct {
	NodeID uuid.UUID `path:"nodeId"`
	Engine string    `path:"engine"`
}
type recipeUpdateInput struct {
	Path recipePath
	Body struct {
		Recipe           json.RawMessage `json:"recipe"`
		ExpectedRevision int             `json:"expectedRevision"`
	}
}
type recipeReply struct{ Body json.RawMessage }

var recipeTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9]+)?$`)
var recipeSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func registerRecipeSelections(api huma.API, store *Store) {
	const path = "/api/nodes/{nodeId}/core-recipe-selections/{engine}"
	huma.Register(api, huma.Operation{OperationID: "nodeCoreRecipeSelection", Method: "GET", Path: path}, func(ctx context.Context, in *recipePath) (*recipeReply, error) {
		if !knownRecipe(in.Engine) {
			return nil, fmt.Errorf("invalid engine: %w", huma.Error400BadRequest("invalid engine"))
		}
		b, e := store.readSelection(ctx, in.NodeID, in.Engine)
		if e != nil {
			return nil, selectionError(e)
		}
		return &recipeReply{Body: b}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateNodeCoreRecipeSelection", Method: "PUT", Path: path}, func(ctx context.Context, in *recipeUpdateInput) (*recipeReply, error) {
		if !knownRecipe(in.Path.Engine) {
			return nil, fmt.Errorf("invalid engine: %w", huma.Error400BadRequest("invalid engine"))
		}
		if len(in.Body.Recipe) > 0 && string(in.Body.Recipe) != "null" {
			if e := validateRecipe(in.Path.Engine, in.Body.Recipe); e != nil {
				return nil, e
			}
		}
		b, e := store.writeSelection(ctx, in.Path.NodeID, in.Path.Engine, in.Body.Recipe, in.Body.ExpectedRevision)
		if e != nil {
			return nil, selectionError(e)
		}
		return &recipeReply{Body: b}, nil
	})
}

func knownRecipe(e string) bool {
	return slices.Contains([]string{"naive", "amneziawg", "tproxy-server"}, e)
}
func validateRecipe(engine string, raw json.RawMessage) error {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m["engine"] != engine {
		return fmt.Errorf("invalid recipe: %w", huma.Error400BadRequest("RECIPE_INVALID"))
	}
	keys := map[string][]string{"naive": {"engine", "caddy", "xcaddy", "forwardproxy"}, "amneziawg": {"engine", "moduleTag", "moduleCommit", "toolsTag", "toolsCommit"}, "tproxy-server": {"engine", "commit"}}[engine]
	if len(m) != len(keys) {
		return fmt.Errorf("invalid recipe: %w", huma.Error400BadRequest("RECIPE_INVALID"))
	}
	for _, k := range keys {
		if _, ok := m[k].(string); !ok {
			return fmt.Errorf("invalid recipe: %w", huma.Error400BadRequest("RECIPE_INVALID"))
		}
	}
	if engine == "amneziawg" {
		for _, k := range []string{"moduleTag", "toolsTag"} {
			if !recipeTag.MatchString(m[k].(string)) {
				return fmt.Errorf("invalid recipe: %w", huma.Error400BadRequest("RECIPE_INVALID"))
			}
		}
		for _, k := range []string{"moduleCommit", "toolsCommit"} {
			if !recipeSHA.MatchString(m[k].(string)) {
				return fmt.Errorf("invalid recipe: %w", huma.Error400BadRequest("RECIPE_INVALID"))
			}
		}
	}
	return nil
}

func selectionError(e error) error {
	var code codeError
	if !errors.As(e, &code) {
		return fmt.Errorf("recipe selection failed: %w", huma.Error500InternalServerError("Internal server error"))
	}
	switch code.Error() {
	case "NODE_NOT_FOUND":
		return fmt.Errorf("recipe selection node missing: %w", huma.Error404NotFound(code.Error()))
	case "RECIPE_CHANGED":
		return fmt.Errorf("recipe selection changed: %w", huma.Error409Conflict(code.Error()))
	default:
		return fmt.Errorf("recipe selection unavailable: %w", huma.Error500InternalServerError("Internal server error"))
	}
}
func (s *Store) readSelection(ctx context.Context, id uuid.UUID, engine string) ([]byte, error) {
	db := s.db
	raw, e := readNodeCoreRecipes(ctx, db, id)
	if e != nil {
		if errors.Is(e, errRecipeNodeMissing) {
			return nil, errCode("NODE_NOT_FOUND")
		}
		return nil, fmt.Errorf("read node recipe: %w", e)
	}
	return selectionJSON(raw, engine)
}
func selectionJSON(raw []byte, engine string) ([]byte, error) {
	var all map[string]json.RawMessage
	if len(raw) == 0 || string(raw) == "null" {
		all = map[string]json.RawMessage{}
	} else if json.Unmarshal(raw, &all) != nil {
		return nil, errCode("RECIPE_INVALID")
	}
	var row struct {
		Recipe   json.RawMessage `json:"recipe"`
		Revision int             `json:"revision"`
	}
	if b := all[engine]; len(b) > 0 && json.Unmarshal(b, &row) != nil {
		return nil, errCode("RECIPE_INVALID")
	}
	if len(row.Recipe) == 0 {
		row.Recipe = json.RawMessage("null")
	}
	b, err := json.Marshal(map[string]any{"recipe": json.RawMessage(row.Recipe), "revision": row.Revision})
	if err != nil {
		return nil, fmt.Errorf("encode recipe selection: %w", err)
	}
	return b, nil
}
func (s *Store) writeSelection(ctx context.Context, id uuid.UUID, engine string, recipe json.RawMessage, expected int) (out []byte, e error) {
	db := s.db
	if expected < 0 {
		return nil, errCode("RECIPE_INVALID")
	}
	e = withRecipeWriteTx(ctx, db, func(q *sqlcgen.Queries) error {
		raw, x := lockNodeCoreRecipes(ctx, q, id)
		if x != nil {
			if errors.Is(x, errRecipeNodeMissing) {
				return errCode("NODE_NOT_FOUND")
			}
			return fmt.Errorf("read node recipe for update: %w", x)
		}
		var all map[string]json.RawMessage
		if len(raw) == 0 || string(raw) == "null" {
			all = map[string]json.RawMessage{}
		} else if json.Unmarshal(raw, &all) != nil {
			return errCode("RECIPE_INVALID")
		}
		var row struct {
			Recipe   json.RawMessage `json:"recipe"`
			Revision int             `json:"revision"`
		}
		if b := all[engine]; len(b) > 0 && json.Unmarshal(b, &row) != nil {
			return errCode("RECIPE_INVALID")
		}
		if row.Revision != expected {
			return errCode("RECIPE_CHANGED")
		}
		if len(recipe) == 0 {
			recipe = json.RawMessage("null")
		}
		all[engine], _ = json.Marshal(map[string]any{"recipe": json.RawMessage(recipe), "revision": expected + 1})
		next, _ := json.Marshal(all)
		if x := q.UpdateNodeCoreRecipes(ctx, sqlcgen.UpdateNodeCoreRecipesParams{ID: id, Recipes: next}); x != nil {
			return fmt.Errorf("save node recipe: %w", x)
		}
		out, _ = selectionJSON(next, engine)
		return nil
	})
	if e != nil {
		return nil, fmt.Errorf("update recipe selection transaction: %w", e)
	}
	return out, nil
}

type codeError string

func (e codeError) Error() string { return string(e) }
func errCode(s string) error      { return codeError(s) }
