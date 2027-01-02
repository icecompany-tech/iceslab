package profilehistory

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type restoreOutput struct{ Body RestoreResult }

func actorOf(ctx context.Context) *Actor {
	p, ok := kernel.ActingPrincipal(ctx)
	if !ok {
		return nil
	}
	if p.Token != nil {
		return &Actor{"apiToken", p.Token.Name}
	}
	if p.AdminLabel != "" {
		return &Actor{"admin", p.AdminLabel}
	}
	return nil
}
func editFailure(e error) *httpjson.Answer {
	var r *EditRefusal
	if errors.As(e, &r) {
		return &httpjson.Answer{Status: r.Status, Body: r.Body}
	}
	var c *hostcreate.Refusal
	if errors.As(e, &c) {
		return &httpjson.Answer{Status: c.Status, Body: c.Body}
	}
	var z *profileinput.ValidationError
	if errors.As(e, &z) {
		return &httpjson.Answer{Status: 400, Body: map[string]any{"error": "VALIDATION_ERROR", "message": "Invalid input", "issues": z.Issues}}
	}
	var hop *profilecreate.RangeError
	if errors.As(e, &hop) {
		return &httpjson.Answer{Status: 400, Body: map[string]any{"error": "VALIDATION_ERROR", "message": "Invalid input", "issues": []map[string]any{{"code": "custom", "path": []string{"config", hop.Field}, "message": hop.Message}}}}
	}
	return refusal(e)
}
func RegisterRestore(api huma.API, s *Store, deps EditDependencies) {
	huma.Register(api, huma.Operation{Method: "POST", Path: base + "/{revision}/restore", OperationID: "restoreProfileRevision", Summary: "Restore the saved operator settings of a profile", Tags: []string{"profiles"}, RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Required: []string{"expectedCurrentRevision"}, Properties: map[string]*huma.Schema{"expectedCurrentRevision": {Type: "integer", Minimum: new(1.0), Maximum: new(float64(math.MaxInt32))}}}}}}}, func(ctx context.Context, in *diffInput) (*restoreOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		var c httpjson.Check
		if r != nil {
			for _, issue := range r.Fields["issues"].([]any) {
				c.Issue(issue.(map[string]any))
			}
		}
		target := revision(&c, "revision", in.Revision)
		if r = c.Refusal(); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		v, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, refusal(errors.New("body parser unavailable"))
		}
		obj, ok := v.(map[string]any)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("object", []any{}, v))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		const key = "expectedCurrentRevision"
		raw, ok := obj[key]
		if !ok {
			raw = httpjson.AbsentBody{}
		}
		n, ok := raw.(json.Number)
		if !ok {
			c.Issue(httpjson.BodyTypeIssue("number", []any{key}, raw))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		expected := revision(&c, key, n.String())
		if r = c.Refusal(); r != nil {
			return nil, httpjson.Refused(400, r)
		}
		out, e := s.Restore(ctx, deps, id, target, expected, actorOf(ctx))
		if e != nil {
			return nil, editFailure(e)
		}
		return &restoreOutput{Body: out}, nil
	})
}
