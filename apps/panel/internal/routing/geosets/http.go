package geosets

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type tagsInput struct {
	ID    string `path:"id"`
	query url.Values
}

// Resolve keeps the query as it came: zod tells empty from absent.
func (i *tagsInput) Resolve(ctx huma.Context) []error {
	i.query = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type tagsOutput struct{ Body Tags }

// Register adds the route, at the old address.
func Register(api huma.API, r *Reader) {
	huma.Register(api, huma.Operation{
		OperationID: "listGeoSetTags", Method: http.MethodGet, Path: "/api/geo-sets/{id}/tags",
		Parameters: []*huma.Param{httpjson.StringParam("q", false), {Name: "limit", In: "query", Schema: &huma.Schema{Type: "integer"}}},
		Summary:    "The tags of a geo set's verified version", Tags: []string{"geo-sets"},
	}, func(ctx context.Context, in *tagsInput) (*tagsOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		var c httpjson.Check
		q, limit := in.query.Get("q"), 50
		if len(in.query["q"]) > 1 {
			c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{"q"}, "message": "Invalid input: expected string, received array"})
		} else if in.query.Has("q") {
			c.Length("q", q, 0, 64)
		}
		if in.query.Has("limit") {
			lo, hi := 1.0, 2000.0
			if n, ok := c.Number("limit", strings.Join(in.query["limit"], ","), httpjson.NumberRules{Int: true, Min: &lo, Max: &hi}); ok {
				limit = int(n)
			}
		}
		if rf := c.Refusal(); rf != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, rf)
		}
		tags, err := r.Tags(ctx, id, q, limit)
		var rf *kernel.Refusal
		if errors.As(err, &rf) {
			switch rf.Code {
			case CodeNotFound:
				return nil, httpjson.MissingID("geo set", in.ID)
			case CodeNotVerified:
				return nil, httpjson.Refused(http.StatusConflict, rf)
			}
		}
		if err != nil {
			return nil, err
		}
		return &tagsOutput{Body: tags}, nil
	})
}
