package users

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type oneInput struct {
	ID string `path:"id"`
}

type deliveryOutput struct{ Body Delivery }

// Register adds the route, at the old address.
func Register(api huma.API, v *View) {
	huma.Register(api, huma.Operation{
		OperationID: "getUserDelivery", Method: http.MethodGet, Path: "/api/users/{id}/delivery",
		Summary: "What the user is served: the routing preset and the format", Tags: []string{"users"},
	}, func(ctx context.Context, in *oneInput) (*deliveryOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		d, err := v.Delivery(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) {
			// This route answered its 404 with the code alone (users.routes.ts:157).
			return nil, &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{"error": r.Code}}
		}
		if err != nil {
			return nil, err
		}
		return &deliveryOutput{Body: d}, nil
	})
}
