package cascades

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type listBody struct {
	Cascades []Cascade `json:"cascades"`
	// Fields is what this server renders, answered with no cascade too.
	Fields []string `json:"fields"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Cascade
}

type readService interface {
	List(context.Context) ([]Cascade, error)
	Get(context.Context, uuid.UUID) (Cascade, error)
}

type deleteService interface {
	Delete(context.Context, uuid.UUID) error
}

// RegisterUpdate exposes the presence-aware scalar portion of PUT. Topology
// arrays are rejected by the writer until reconciliation is available.
func RegisterUpdate(api huma.API, updater interface {
	UpdateFields(context.Context, uuid.UUID, input.Update) error
}, reader readService) {
	type item struct {
		ID string `path:"id"`
	}
	op := huma.Operation{OperationID: "updateCascade", Method: http.MethodPut, Path: "/api/cascades/{id}", Summary: "Update a cascade", Tags: []string{"cascades"}}
	op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object"}}}}
	huma.Register(api, op, func(ctx context.Context, in *item) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok || len(raw) == 0 {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "request body is required"))
		}
		patch, err := input.ParseUpdate(raw)
		if err != nil {
			var bad *input.ValidationError
			if errors.As(err, &bad) {
				answer := httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", bad.Error()))
				answer.Body["issues"] = bad.Issues
				return nil, answer
			}
			return nil, err
		}
		if err := updater.UpdateFields(ctx, id, patch); errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Cascade", in.ID)
		} else if err != nil {
			return nil, err
		}
		cascade, err := reader.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: cascade}, nil
	})
}

// Register adds the module's routes.
func Register(api huma.API, s readService) {
	huma.Register(api, huma.Operation{
		OperationID: "listCascades",
		Method:      http.MethodGet,
		Path:        "/api/cascades",
		Summary:     "The cascades, oldest first",
		Tags:        []string{"cascades"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		cascades, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: listBody{Cascades: cascades, Fields: Fields()}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getCascade",
		Method:      http.MethodGet,
		Path:        "/api/cascades/{id}",
		Summary:     "One cascade",
		Tags:        []string{"cascades"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		cascade, err := s.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Cascade", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: cascade}, nil
	})
}

// RegisterDelete adds the destructive cascade operation to the authenticated
// operator group. It deliberately maps policy references before generic errors
// so the UI can name the conflicting policies.
func RegisterDelete(api huma.API, s deleteService) {
	huma.Register(api, huma.Operation{
		OperationID:   "deleteCascade",
		Method:        http.MethodDelete,
		Path:          "/api/cascades/{id}",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"cascades"},
	}, func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		err := s.Delete(ctx, id)
		var conflict *DirectionInUseError
		if errors.As(err, &conflict) {
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("DIRECTION_IN_USE_BY_POLICY", conflict.Error()))
		}
		if errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Cascade", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
