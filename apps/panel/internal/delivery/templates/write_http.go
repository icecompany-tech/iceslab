package templates

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"math"
)

func actorOf(ctx context.Context) *Actor {
	p, ok := kernel.ActingPrincipal(ctx)
	if !ok {
		return nil
	}
	if p.Token != nil {
		return &Actor{Type: "apiToken", Name: p.Token.Name}
	}
	if p.AdminID != "" && p.AdminLabel != "" {
		return &Actor{Type: "admin", Name: p.AdminLabel}
	}
	return nil
}
func writeFailure(e error) *httpjson.Answer {
	var invalid *invalidTemplate
	if errors.As(e, &invalid) {
		b := map[string]any{"error": "TEMPLATE_INVALID", "message": invalid.Error()}
		if invalid.line > 0 {
			b["line"] = invalid.line
		}
		if invalid.column > 0 {
			b["column"] = invalid.column
		}
		return &httpjson.Answer{Status: 400, Body: b}
	}
	var w *writeError
	if errors.As(e, &w) {
		b := map[string]any{"error": w.code}
		if w.message != "" {
			b["message"] = w.message
		}
		if w.current != nil {
			b["currentRevision"] = *w.current
		}
		if w.code == "TEMPLATE_NAME_TAKEN" {
			b["field"] = "name"
		}
		status := 409
		if w.code == "NOT_FOUND" {
			status = 404
		}
		return &httpjson.Answer{Status: status, Body: b}
	}
	return historyError(e)
}

type requestFields struct {
	httpjson.Check
	obj map[string]any
}

func fields(ctx context.Context, optional bool) (requestFields, *httpjson.Answer) {
	v, ok := httpjson.ParsedBody(ctx)
	var f requestFields
	if !ok {
		return f, historyError(errors.New("request parser unavailable"))
	}
	if optional {
		_, missing := v.(httpjson.AbsentBody)
		if missing || v == nil {
			return f, nil
		}
	}
	f.obj, ok = v.(map[string]any)
	if !ok {
		f.Issue(httpjson.BodyTypeIssue("object", []any{}, v))
		return f, httpjson.Refused(400, f.Refusal())
	}
	return f, nil
}
func (f *requestFields) value(k string) (any, bool) {
	if v, ok := f.obj[k]; ok {
		return v, true
	}
	return httpjson.AbsentBody{}, false
}
func (f *requestFields) text(k string, required bool) *string {
	v, exists := f.value(k)
	if !exists && !required {
		return nil
	}
	s, ok := v.(string)
	if !ok {
		f.Issue(httpjson.BodyTypeIssue("string", []any{k}, v))
		return nil
	}
	if k == "name" {
		s = trim(s)
		if s == "" {
			f.Issue(map[string]any{"origin": "string", "code": "too_small", "minimum": 1, "inclusive": true, "path": []string{k}, "message": "Name is required"})
		}
	}
	max, msg := maxBody, "the template is larger than 256 KiB"
	if k == "name" {
		max, msg = 64, "Name too long"
	}
	if httpjson.UTF16Length(s) > max {
		f.Issue(map[string]any{"origin": "string", "code": "too_big", "maximum": max, "inclusive": true, "path": []string{k}, "message": msg})
	}
	return &s
}
func (f *requestFields) kind(required bool) *string {
	v, ok := f.value("type")
	if !ok && !required {
		return nil
	}
	s, _ := v.(string)
	names := []string{"mihomo", "stash", "clash", "singbox", "xray-json-array", "xray-json"}
	if !f.Enum("type", s, names) {
		return nil
	}
	return &s
}
func (f *requestFields) revision(required bool) *int32 {
	const k = "expectedCurrentRevision"
	v, ok := f.value(k)
	if !ok && !required {
		return nil
	}
	n, ok := v.(json.Number)
	if !ok {
		f.Issue(httpjson.BodyTypeIssue("number", []any{k}, v))
		return nil
	}
	max := float64(math.MaxInt32)
	result, ok := f.Number(k, n.String(), httpjson.NumberRules{Int: true, Positive: true, Max: &max})
	if !ok {
		return nil
	}
	x := int32(result)
	return &x
}
func (f *requestFields) result() *httpjson.Answer {
	if e := f.Refusal(); e != nil {
		return httpjson.Refused(400, e)
	}
	return nil
}

type editOutput struct{ Body editable }
type restoreOutput struct {
	Body struct {
		Template TemplateDTO `json:"template"`
		Revision int64          `json:"currentRevision"`
	}
}
type importOutput struct {
	Body struct {
		Template draft `json:"template"`
	}
}
type idPath struct {
	ID string `path:"id"`
}

func op(id, method, path string, status int, required []string, properties map[string]*huma.Schema) huma.Operation {
	o := huma.Operation{OperationID: id, Method: method, Path: base + path, Summary: id, Tags: []string{"subscription-templates"}, DefaultStatus: status}
	if properties != nil {
		o.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Required: required, Properties: properties}}}}
	}
	return o
}
func requestProperties(names ...string) map[string]*huma.Schema {
	m := map[string]*huma.Schema{}
	for _, n := range names {
		p := &huma.Schema{Type: "string"}
		switch n {
		case "type":
			p.Enum = []any{"mihomo", "stash", "clash", "singbox", "xray-json-array", "xray-json"}
		case "name":
			p.MinLength = new(1)
			p.MaxLength = new(64)
		case "body":
			p.MaxLength = new(maxBody)
		case "expectedCurrentRevision":
			p.Type = "integer"
			p.Minimum = new(1.0)
			p.Maximum = new(float64(math.MaxInt32))
		}
		m[n] = p
	}
	return m
}

// RegisterWrites expects the same body parser and authorization gates as the
// operator API. Restoration from history additionally requires a real session.
func RegisterWrites(regular, history huma.API, s *Store) {
	huma.Register(regular, op("createSubscriptionTemplate", "POST", "", 201, []string{"type", "name", "body"}, requestProperties("type", "name", "body")), func(ctx context.Context, _ *struct{}) (*editOutput, error) {
		f, bad := fields(ctx, false)
		if bad != nil {
			return nil, bad
		}
		typ := f.kind(true)
		name := f.text("name", true)
		body := f.text("body", true)
		if e := f.result(); e != nil {
			return nil, e
		}
		out, e := s.create(ctx, *typ, *name, *body, actorOf(ctx))
		if e != nil {
			return nil, writeFailure(e)
		}
		return &editOutput{Body: out}, nil
	})
	huma.Register(regular, op("updateSubscriptionTemplate", "PUT", "/{id}", 200, nil, requestProperties("name", "body", "expectedCurrentRevision")), func(ctx context.Context, in *idPath) (*editOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		f, bad := fields(ctx, false)
		if bad != nil {
			return nil, bad
		}
		ed := edit{name: f.text("name", false), body: f.text("body", false), expected: f.revision(false)}
		if e := f.result(); e != nil {
			return nil, e
		}
		out, e := s.update(ctx, id, ed, actorOf(ctx))
		if e != nil {
			return nil, writeFailure(e)
		}
		return &editOutput{Body: out}, nil
	})
	huma.Register(regular, op("deleteSubscriptionTemplate", "DELETE", "/{id}", 204, nil, nil), func(ctx context.Context, in *idPath) (*struct{}, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		if e := s.remove(ctx, id); e != nil {
			return nil, writeFailure(e)
		}
		return nil, nil
	})
	huma.Register(regular, op("restoreDefaultSubscriptionTemplate", "POST", "/{id}/restore-default", 200, nil, requestProperties("expectedCurrentRevision")), func(ctx context.Context, in *idPath) (*editOutput, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		f, bad := fields(ctx, true)
		if bad != nil {
			return nil, bad
		}
		n := f.revision(false)
		if e := f.result(); e != nil {
			return nil, e
		}
		out, e := s.restoreDefault(ctx, id, n, actorOf(ctx))
		if e != nil {
			return nil, writeFailure(e)
		}
		return &editOutput{Body: out}, nil
	})
	huma.Register(history, op("restoreSubscriptionTemplateRevision", "POST", "/{id}/revisions/{revision}/restore", 200, []string{"expectedCurrentRevision"}, requestProperties("expectedCurrentRevision")), func(ctx context.Context, in *revisionPath) (*restoreOutput, error) {
		if bad := sessionRefusal(ctx); bad != nil {
			return nil, bad
		}
		id, r := httpjson.ParseUUID("id", in.ID)
		var c httpjson.Check
		if r != nil {
			for _, i := range r.Fields["issues"].([]any) {
				c.Issue(i.(map[string]any))
			}
		}
		target := positiveRevision(&c, "revision", in.Revision)
		if e := c.Refusal(); e != nil {
			return nil, httpjson.Refused(400, e)
		}
		f, bad := fields(ctx, false)
		if bad != nil {
			return nil, bad
		}
		n := f.revision(true)
		if e := f.result(); e != nil {
			return nil, e
		}
		out, e := s.restore(ctx, id, target, *n, actorOf(ctx))
		if e != nil {
			return nil, writeFailure(e)
		}
		result := &restoreOutput{}
		result.Body.Template = out.TemplateDTO
		result.Body.Revision = out.CurrentRevision
		return result, nil
	})
	huma.Register(regular, op("importSubscriptionTemplate", "POST", "/import", 200, []string{"body"}, requestProperties("body", "type")), func(ctx context.Context, _ *struct{}) (*importOutput, error) {
		f, bad := fields(ctx, false)
		if bad != nil {
			return nil, bad
		}
		body := f.text("body", true)
		typ := f.kind(false)
		if e := f.result(); e != nil {
			return nil, e
		}
		d, e := importDraft(*body, typ)
		if e != nil {
			return nil, writeFailure(e)
		}
		out := &importOutput{}
		out.Body.Template = d
		return out, nil
	})
}
