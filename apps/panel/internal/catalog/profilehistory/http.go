package profilehistory

import (
	"context"
	"errors"
	"math"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type pageInput struct {
	ID     string `path:"id"`
	before []string
}

func (i *pageInput) Resolve(c huma.Context) []error {
	i.before = httpjson.ParseQuery(c.URL().RawQuery)["before"]
	return nil
}

type diffInput struct {
	ID       string `path:"id"`
	Revision string `path:"revision"`
}
type listOutput struct{ Body History }
type diffOutput struct{ Body Diff }

const base = "/api/profiles/{id}/revisions"

func revision(c *httpjson.Check, key, value string) int32 {
	limit := float64(math.MaxInt32)
	n, _ := c.Number(key, value, httpjson.NumberRules{Int: true, Positive: true, Max: &limit})
	return int32(n)
}
func refusal(e error) *httpjson.Answer {
	if errors.Is(e, errMissing) {
		return &httpjson.Answer{Status: 404, Body: map[string]any{"error": "PROFILE_REVISION_NOT_FOUND"}}
	}
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

// RegisterReads takes the operator API with its normal authentication and scope
// middleware. These reads accept unselected tokens carrying profiles:read.
func RegisterReads(api huma.API, s *Store) {
	huma.Register(api, huma.Operation{OperationID: "listProfileRevisions", Method: "GET", Path: base, Summary: "List profile revisions", Tags: []string{"profiles"}, Parameters: []*huma.Param{httpjson.StringParam("before", false)}}, func(ctx context.Context, in *pageInput) (*listOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		var before *int32
		if len(in.before) > 0 {
			var c httpjson.Check
			n := revision(&c, "before", strings.Join(in.before, ","))
			if r = c.Refusal(); r != nil {
				return nil, httpjson.Refused(400, r)
			}
			before = &n
		}
		o, e := s.History(ctx, id, before)
		if e != nil {
			return nil, refusal(e)
		}
		return &listOutput{Body: o}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "diffProfileRevision", Method: "GET", Path: base + "/{revision}/diff", Summary: "Compare the current profile with a saved revision", Tags: []string{"profiles"}}, func(ctx context.Context, in *diffInput) (*diffOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		var c httpjson.Check
		if r != nil {
			for _, issue := range r.Fields["issues"].([]any) {
				c.Issue(issue.(map[string]any))
			}
		}
		n := revision(&c, "revision", in.Revision)
		if r = c.Refusal(); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		o, e := s.Compare(ctx, id, n)
		if e != nil {
			return nil, refusal(e)
		}
		return &diffOutput{Body: o}, nil
	})
}
