package geosets

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listBody struct {
	GeoSets []Set `json:"geoSets"`
}

type listOutput struct{ Body listBody }

type oneInput struct {
	ID string `path:"id"`
}

type setOutput struct{ Body Set }

type planOutput struct{ Body Plan }

// refused answers a refusal: 404 for no set, 409 for one with no verified version.
func refused(err error, requestedID string) error {
	var r *kernel.Refusal
	if !errors.As(err, &r) {
		return err
	}
	if r.Code == CodeNotVerified {
		return fmt.Errorf("geo set is not verified: %w", httpjson.Refused(http.StatusConflict, r))
	}
	if r.Code == CodeNotFound {
		return fmt.Errorf("geo set not found: %w", httpjson.MissingID("geo set", requestedID))
	}
	return err
}

type readService interface {
	List(context.Context) ([]Set, error)
	Get(context.Context, uuid.UUID) (Set, error)
	Plan(context.Context, uuid.UUID) (Plan, error)
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, v readService) {
	huma.Register(api, huma.Operation{
		OperationID: "listGeoSets", Method: http.MethodGet, Path: "/api/geo-sets",
		Summary: "The geo sets, with the rules and nodes they reach", Tags: []string{"geo-sets"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		list, err := v.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list geo sets: %w", err)
		}
		return &listOutput{Body: listBody{GeoSets: list}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getGeoSet", Method: http.MethodGet, Path: "/api/geo-sets/{id}",
		Summary: "One geo set", Tags: []string{"geo-sets"},
	}, func(ctx context.Context, in *oneInput) (*setOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		s, err := v.Get(ctx, id)
		if err != nil {
			return nil, refused(err, in.ID)
		}
		return &setOutput{Body: s}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getGeoSetRolloutPlan", Method: http.MethodGet, Path: "/api/geo-sets/{id}/rollout-plan",
		Summary: "What a rollout of the current version would send, restart and break", Tags: []string{"geo-sets"},
	}, func(ctx context.Context, in *oneInput) (*planOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		p, err := v.Plan(ctx, id)
		if err != nil {
			return nil, refused(err, in.ID)
		}
		return &planOutput{Body: p}, nil
	})
}
