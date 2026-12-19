package profiles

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
	Profiles []Profile `json:"profiles"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Profile
}

type keyImpactOutput struct {
	Body KeyImpact
}

type formatsInput struct {
	httpjson.Query
	ID string `path:"id"`
}

type formatsOutput struct {
	Body Formats
}

// notFound answers a refusal 404 in the route's own shape; err passes through.
func notFound(err error, id string, codeOnly bool) error {
	var r *kernel.Refusal
	if !errors.As(err, &r) || r.Code != CodeNotFound {
		return err
	}
	if codeOnly {
		// This route answered its 404 with the code alone (profiles.routes.ts:87).
		return &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{"error": r.Code}}
	}
	return fmt.Errorf("profile not found: %w", httpjson.MissingID("Profile", id))
}

func pathID(raw string) (uuid.UUID, error) {
	id, refusal := httpjson.ParseUUID("id", raw)
	if refusal != nil {
		return uuid.UUID{}, fmt.Errorf("parse profile id: %w", httpjson.Refused(http.StatusBadRequest, refusal))
	}
	return id, nil
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, v *View) {
	huma.Register(api, huma.Operation{
		OperationID: "listProfiles",
		Method:      http.MethodGet,
		Path:        "/api/profiles",
		Parameters:  []*huma.Param{httpjson.StringParam("protocol", false)},
		Summary:     "The profiles, with how many people each reaches",
		Tags:        []string{"profiles"},
	}, func(ctx context.Context, in *httpjson.Query) (*listOutput, error) {
		protocol, refusal := in.OptionalEnum("protocol", Protocols())
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		list, err := v.List(ctx, protocol)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: listBody{Profiles: list}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getProfile",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}",
		Summary:     "One profile",
		Tags:        []string{"profiles"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		p, err := v.Get(ctx, id)
		if err != nil {
			return nil, notFound(err, in.ID, false)
		}
		return &oneOutput{Body: p}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getProfileKeyImpact",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/key-impact",
		Summary:     "What a new key on the profile would cost",
		Tags:        []string{"profiles"},
	}, func(ctx context.Context, in *oneInput) (*keyImpactOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		k, err := v.KeyImpact(ctx, id)
		if err != nil {
			return nil, notFound(err, in.ID, true)
		}
		return &keyImpactOutput{Body: k}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getProfileFormats",
		Method:      http.MethodGet,
		Path:        "/api/profiles/{id}/formats",
		Parameters:  []*huma.Param{httpjson.StringParam("securityLayer", false)},
		Summary:     "Which subscription formats carry the profile, and why not",
		Tags:        []string{"profiles"},
	}, func(ctx context.Context, in *formatsInput) (*formatsOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		layer, refusal := in.OptionalEnum("securityLayer", SecurityLayers())
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		f, err := v.Formats(ctx, id, deref(layer))
		if err != nil {
			return nil, notFound(err, in.ID, false)
		}
		return &formatsOutput{Body: f}, nil
	})
}
