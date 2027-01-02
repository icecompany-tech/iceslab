package appsettings

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type publicOutput struct{ Body map[string]json.RawMessage }

// RegisterPublic exposes only rows the operator has marked public.
func RegisterPublic(api huma.API, settings *Settings) {
	huma.Register(api, huma.Operation{
		OperationID: "getPublicSettings", Method: http.MethodGet, Path: "/api/settings/public",
		Summary: "Read public panel settings",
	}, func(ctx context.Context, _ *struct{}) (*publicOutput, error) {
		values, err := settings.store.publicValues(ctx)
		if err != nil {
			return nil, &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
		}
		return &publicOutput{Body: values}, nil
	})
}
