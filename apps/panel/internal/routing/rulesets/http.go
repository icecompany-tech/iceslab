package rulesets

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
)

type idInput struct {
	ID string `path:"id"`
}
type listOutput struct {
	Body struct {
		RuleSets []RuleSet `json:"ruleSets"`
	}
}
type oneOutput struct{ Body RuleSet }
type refreshOutput struct{ Body RuleSet }

type store interface {
	List(context.Context) ([]RuleSet, error)
	Get(context.Context, uuid.UUID) (RuleSet, error)
	Save(context.Context, *uuid.UUID, Input) (RuleSet, error)
	Refresh(context.Context, uuid.UUID) (RuleSet, error)
	Delete(context.Context, uuid.UUID) error
}

func ruleSetRequestBody(update bool) *huma.RequestBody {
	required := []string{"name", "kind", "source"}
	if update {
		required = append(required, "expectedRevision")
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{
		Type: "object",
		Properties: map[string]*huma.Schema{
			"name":             {Type: "string", MinLength: new(1), MaxLength: new(100)},
			"kind":             {Type: "string", Enum: []any{"domain", "ip"}},
			"source":           {Type: "string", Enum: []any{"manual", "url"}},
			"entries":          {Type: "array", Items: &huma.Schema{Type: "string", MaxLength: new(1024)}, MaxItems: new(16384)},
			"url":              {Type: "string", MaxLength: new(2048), Nullable: true},
			"refreshHours":     {Type: "integer", Minimum: new(1.0), Maximum: new(720.0), Default: 24},
			"expectedRevision": {Type: "integer", Minimum: new(1.0)},
		},
		Required: required,
		OneOf: []*huma.Schema{
			{Properties: map[string]*huma.Schema{"source": {Type: "string", Enum: []any{"manual"}}, "url": {Type: "null"}}},
			{Required: []string{"url"}, Properties: map[string]*huma.Schema{"source": {Type: "string", Enum: []any{"url"}}, "url": {Type: "string", Format: "uri", Pattern: "^[Hh][Tt][Tt][Pp][Ss]://[^/?#]+"}}},
		},
	}}}}
}

func readInput(ctx context.Context) (Input, error) {
	raw, ok := httpjson.ParsedJSON(ctx)
	if !ok {
		return Input{}, errors.New("invalid request body")
	}
	return Parse(raw)
}

func Register(api huma.API, s store) {
	huma.Register(api, huma.Operation{OperationID: "listRuleSets", Method: http.MethodGet, Path: "/api/rule-sets"}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		rows, err := s.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list rule sets: %w", err)
		}
		o := &listOutput{}
		o.Body.RuleSets = rows
		return o, nil
	})
	huma.Register(api, huma.Operation{OperationID: "getRuleSet", Method: http.MethodGet, Path: "/api/rule-sets/{id}"}, func(ctx context.Context, in *idInput) (*oneOutput, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid id")
		}
		r, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
		}
		if err != nil {
			return nil, fmt.Errorf("read rule set: %w", err)
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "createRuleSet", Method: http.MethodPost, Path: "/api/rule-sets", DefaultStatus: http.StatusCreated}, func(ctx context.Context, _ *struct{}) (*oneOutput, error) {
		in, err := readInput(ctx)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		r, err := s.Save(ctx, nil, in)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateRuleSet", Method: http.MethodPut, Path: "/api/rule-sets/{id}"}, func(ctx context.Context, in *idInput) (*oneOutput, error) {
		body, err := readInput(ctx)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid id")
		}
		if body.ExpectedRevision == nil {
			return nil, huma.Error400BadRequest("expectedRevision is required")
		}
		r, err := s.Save(ctx, &id, body)
		if errors.Is(err, ErrNotFound) {
			return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
		}
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "refreshRuleSet", Method: http.MethodPost, Path: "/api/rule-sets/{id}/refresh"}, func(ctx context.Context, in *idInput) (*refreshOutput, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid id")
		}
		r, err := s.Refresh(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
		}
		if errors.Is(err, geosets.ErrRuleURL) {
			return nil, huma.Error400BadRequest("RULE_SET_INVALID")
		}
		if err != nil {
			return nil, fmt.Errorf("refresh rule set: %w", err)
		}
		return &refreshOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "deleteRuleSet", Method: http.MethodDelete, Path: "/api/rule-sets/{id}", DefaultStatus: http.StatusNoContent}, func(ctx context.Context, in *idInput) (*struct{}, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid id")
		}
		if err = s.Delete(ctx, id); errors.Is(err, ErrNotFound) {
			return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
		}
		if err != nil {
			return nil, fmt.Errorf("delete rule set: %w", err)
		}
		return &struct{}{}, nil
	})
	paths := api.OpenAPI().Paths
	paths["/api/rule-sets"].Post = documentRuleSetWrite(paths["/api/rule-sets"].Post, ruleSetRequestBody(false))
	paths["/api/rule-sets/{id}"].Put = documentRuleSetWrite(paths["/api/rule-sets/{id}"].Put, ruleSetRequestBody(true))
}

func documentRuleSetWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}
