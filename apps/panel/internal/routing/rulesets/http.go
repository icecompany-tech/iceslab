package rulesets

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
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

func Register(api huma.API, s *Store) {
	huma.Register(api, huma.Operation{OperationID: "listRuleSets", Method: http.MethodGet, Path: "/api/rule-sets"}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		rows, err := s.List(ctx)
		if err != nil {
			return nil, err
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
			return nil, err
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "createRuleSet", Method: http.MethodPost, Path: "/api/rule-sets", DefaultStatus: http.StatusCreated}, func(ctx context.Context, in *Input) (*oneOutput, error) {
		r, err := s.Save(ctx, nil, *in)
		if err != nil {
			return nil, huma.Error400BadRequest(err.Error())
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, huma.Operation{OperationID: "updateRuleSet", Method: http.MethodPut, Path: "/api/rule-sets/{id}"}, func(ctx context.Context, in *struct {
		ID   string `path:"id"`
		Body Input
	}) (*oneOutput, error) { id, err := uuid.Parse(in.ID); if err != nil {
		return nil, huma.Error400BadRequest("invalid id")
	}; r, err := s.Save(ctx, &id, in.Body); if errors.Is(err, ErrNotFound) {
		return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
	}; if err != nil {
		return nil, huma.Error400BadRequest(err.Error())
	}; return &oneOutput{Body: r}, nil })
	huma.Register(api, huma.Operation{OperationID: "refreshRuleSet", Method: http.MethodPost, Path: "/api/rule-sets/{id}/refresh"}, func(ctx context.Context, in *idInput) (*refreshOutput, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, huma.Error400BadRequest("invalid id")
		}
		r, err := s.Refresh(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, huma.Error404NotFound("RULE_SET_NOT_FOUND")
		}
		if err != nil {
			return nil, err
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
			return nil, err
		}
		return &struct{}{}, nil
	})
}
