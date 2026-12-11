package corereleases

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
type recipeBody struct {
	Body struct {
		Recipe           json.RawMessage `json:"recipe"`
		ExpectedRevision int             `json:"expectedRevision"`
	}
}
type recipeReply struct{ Body json.RawMessage }

var recipeTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9]+)?$`)
var recipeSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func RegisterRecipeSelections(api huma.API, db *pgxpool.Pool) {
	huma.Register(api, huma.Operation{OperationID: "coreReleaseRecipeDetail", Method: http.MethodGet, Path: base + "/{engine}/recipe"}, func(_ context.Context, in *recipePath) (*recipeReply, error) {
		b, ok := RecipeDetail(in.Engine)
		if !ok {
			return nil, huma.Error400BadRequest("invalid engine")
		}
		return &recipeReply{Body: b}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "nodeCoreRecipeSelection", Method: http.MethodGet, Path: "/api/nodes/{nodeId}/core-recipe-selections/{engine}"}, func(ctx context.Context, in *recipePath) (*recipeReply, error) {
		if !knownRecipe(in.Engine) {
			return nil, huma.Error400BadRequest("invalid engine")
		}
		b, e := readSelection(ctx, db, in.NodeID, in.Engine)
		if e != nil {
			return nil, selectionError(e)
		}
		return &recipeReply{Body: b}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateNodeCoreRecipeSelection", Method: http.MethodPut, Path: "/api/nodes/{nodeId}/core-recipe-selections/{engine}"}, func(ctx context.Context, in *recipeUpdateInput) (*recipeReply, error) {
		if !knownRecipe(in.Path.Engine) {
			return nil, huma.Error400BadRequest("invalid engine")
		}
		if len(in.Body.Recipe) > 0 && string(in.Body.Recipe) != "null" {
			if e := validateRecipe(in.Path.Engine, in.Body.Recipe); e != nil {
				return nil, e
			}
		}
		b, e := writeSelection(ctx, db, in.Path.NodeID, in.Path.Engine, in.Body.Recipe, in.Body.ExpectedRevision)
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
		return huma.Error400BadRequest("RECIPE_INVALID")
	}
	keys := map[string][]string{"naive": {"engine", "caddy", "xcaddy", "forwardproxy"}, "amneziawg": {"engine", "moduleTag", "moduleCommit", "toolsTag", "toolsCommit"}, "tproxy-server": {"engine", "commit"}}[engine]
	if len(m) != len(keys) {
		return huma.Error400BadRequest("RECIPE_INVALID")
	}
	for _, k := range keys {
		if _, ok := m[k].(string); !ok {
			return huma.Error400BadRequest("RECIPE_INVALID")
		}
	}
	if engine == "amneziawg" {
		for _, k := range []string{"moduleTag", "toolsTag"} {
			if !recipeTag.MatchString(m[k].(string)) {
				return huma.Error400BadRequest("RECIPE_INVALID")
			}
		}
		for _, k := range []string{"moduleCommit", "toolsCommit"} {
			if !recipeSHA.MatchString(m[k].(string)) {
				return huma.Error400BadRequest("RECIPE_INVALID")
			}
		}
	}
	return nil
}

func selectionError(e error) error {
	switch e.Error() {
	case "NODE_NOT_FOUND":
		return huma.Error404NotFound(e.Error())
	case "RECIPE_CHANGED":
		return huma.Error409Conflict(e.Error())
	default:
		return huma.Error500InternalServerError("Internal server error")
	}
}
func readSelection(ctx context.Context, db *pgxpool.Pool, id uuid.UUID, engine string) ([]byte, error) {
	var raw []byte
	if e := db.QueryRow(ctx, `SELECT core_recipes FROM nodes WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&raw); e != nil {
		if e == pgx.ErrNoRows {
			return nil, errCode("NODE_NOT_FOUND")
		}
		return nil, e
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
	return json.Marshal(map[string]any{"recipe": json.RawMessage(row.Recipe), "revision": row.Revision})
}
func writeSelection(ctx context.Context, db *pgxpool.Pool, id uuid.UUID, engine string, recipe json.RawMessage, expected int) (out []byte, e error) {
	if expected < 0 {
		return nil, errCode("RECIPE_INVALID")
	}
	e = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var raw []byte
		if x := tx.QueryRow(ctx, `SELECT core_recipes FROM nodes WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&raw); x != nil {
			if x == pgx.ErrNoRows {
				return errCode("NODE_NOT_FOUND")
			}
			return x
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
		if _, x := tx.Exec(ctx, `UPDATE nodes SET core_recipes=$2,updated_at=now() WHERE id=$1`, id, next); x != nil {
			return x
		}
		out, _ = selectionJSON(next, engine)
		return nil
	})
	return out, e
}

type codeError string

func (e codeError) Error() string { return string(e) }
func errCode(s string) error      { return codeError(s) }
