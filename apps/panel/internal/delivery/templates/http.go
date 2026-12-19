package templates

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"math"
	"net/http"
	"strings"
)

const base = "/api/subscription-templates"

type catalogOutput struct {
	Body struct {
		Templates []Template `json:"templates"`
	}
}
type historyOutput struct{ Body History }
type diffOutput struct{ Body Diff }
type revisionPage struct {
	ID     string `path:"id"`
	before []string
}

func (p *revisionPage) Resolve(ctx huma.Context) []error {
	p.before = httpjson.ParseQuery(ctx.URL().RawQuery)["before"]
	return nil
}

type revisionPath struct {
	ID       string `path:"id"`
	Revision string `path:"revision"`
}

func historyError(err error) *httpjson.Answer {
	var miss *missingRevision
	if errors.As(err, &miss) {
		b := map[string]any{"error": "TEMPLATE_REVISION_NOT_FOUND"}
		if miss.current != nil {
			b["currentRevision"] = *miss.current
		}
		return &httpjson.Answer{Status: 404, Body: b}
	}
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}
func positiveRevision(c *httpjson.Check, field, value string) int32 {
	max := float64(math.MaxInt32)
	if n, ok := c.Number(field, value, httpjson.NumberRules{Int: true, Positive: true, Max: &max}); ok {
		return int32(n)
	}
	return 0
}
func sessionRefusal(ctx context.Context) *httpjson.Answer {
	p, ok := kernel.ActingPrincipal(ctx)
	if !ok || p.Token != nil || p.AdminID == "" {
		return &httpjson.Answer{Status: 403, Body: map[string]any{"error": "TEMPLATE_HISTORY_ADMIN_ONLY"}}
	}
	return nil
}

// RegisterReads registers the catalog on the standard scoped API and history on
// a session-only API. The latter must reject tokens and set no-store immediately
// after authentication (before scope checks or request validation).
func RegisterReads(regular, history huma.API, s *Store) {
	huma.Register(regular, huma.Operation{OperationID: "listSubscriptionTemplates", Method: http.MethodGet, Path: base, Summary: "List subscription templates", Tags: []string{"subscription-templates"}}, func(ctx context.Context, _ *struct{}) (*catalogOutput, error) {
		rows, e := s.List(ctx)
		if e != nil {
			return nil, historyError(e)
		}
		out := &catalogOutput{}
		out.Body.Templates = rows
		return out, nil
	})
	huma.Register(history, huma.Operation{OperationID: "listSubscriptionTemplateRevisions", Method: http.MethodGet, Path: base + "/{id}/revisions", Summary: "List template revisions", Tags: []string{"subscription-templates"}, Parameters: []*huma.Param{httpjson.StringParam("before", false)}}, func(ctx context.Context, in *revisionPage) (*historyOutput, error) {
		if bad := sessionRefusal(ctx); bad != nil {
			return nil, bad
		}
		id, bad := httpjson.ParseUUID("id", in.ID)
		if bad != nil {
			return nil, httpjson.Refused(400, bad)
		}
		var before *int32
		if len(in.before) > 0 {
			var c httpjson.Check
			n := positiveRevision(&c, "before", strings.Join(in.before, ","))
			if r := c.Refusal(); r != nil {
				return nil, httpjson.Refused(400, r)
			}
			before = &n
		}
		out, e := s.History(ctx, id, before)
		if e != nil {
			return nil, historyError(e)
		}
		return &historyOutput{Body: out}, nil
	})
	huma.Register(history, huma.Operation{OperationID: "diffSubscriptionTemplateRevision", Method: http.MethodGet, Path: base + "/{id}/revisions/{revision}/diff", Summary: "Compare a template revision to its current document", Tags: []string{"subscription-templates"}}, func(ctx context.Context, in *revisionPath) (*diffOutput, error) {
		if bad := sessionRefusal(ctx); bad != nil {
			return nil, bad
		}
		id, bad := httpjson.ParseUUID("id", in.ID)
		var c httpjson.Check
		if bad != nil {
			for _, v := range bad.Fields["issues"].([]any) {
				c.Issue(v.(map[string]any))
			}
		}
		n := positiveRevision(&c, "revision", in.Revision)
		if r := c.Refusal(); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		out, e := s.Diff(ctx, id, n)
		if e != nil {
			return nil, historyError(e)
		}
		return &diffOutput{Body: out}, nil
	})
}
