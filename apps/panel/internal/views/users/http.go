package users

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type oneInput struct {
	ID string `path:"id"`
}

type deliveryOutput struct{ Body Delivery }

var ErrEndpointPreparation = errors.New("endpoint preparation required")

type endpointReader interface {
	Endpoints(context.Context, uuid.UUID) (contract.EndpointList, error)
}
type endpointsOutput struct{ Body contract.EndpointList }
type endpointRead struct {
	list contract.EndpointList
	err  error
}
type endpointReadKey struct{}

func RegisterEndpoints(api huma.API, reader endpointReader, authoritative http.Handler) {
	var fallback huma.Middlewares
	if authoritative != nil {
		fallback = append(fallback, func(ctx huma.Context, next func(huma.Context)) {
			id, refusal := httpjson.ParseUUID("id", ctx.Param("id"))
			if refusal != nil {
				next(ctx)
				return
			}
			list, err := reader.Endpoints(ctx.Context(), id)
			if errors.Is(err, ErrEndpointPreparation) {
				req, w := humago.Unwrap(ctx)
				authoritative.ServeHTTP(w, req)
				return
			}
			next(huma.WithContext(ctx, context.WithValue(ctx.Context(), endpointReadKey{}, endpointRead{list, err})))
		})
	}
	huma.Register(api, huma.Operation{OperationID: "getUserEndpoints", Method: http.MethodGet, Path: "/api/users/{id}/endpoints", Tags: []string{"users"}, Middlewares: fallback, Summary: "Connection links for this subscriber"}, func(ctx context.Context, in *oneInput) (*endpointsOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		read, ready := ctx.Value(endpointReadKey{}).(endpointRead)
		if !ready {
			read.list, read.err = reader.Endpoints(ctx, id)
		}
		result, err := read.list, read.err
		var denied *kernel.Refusal
		if errors.As(err, &denied) {
			status := http.StatusForbidden
			if denied.Code == "NOT_FOUND" {
				status = http.StatusNotFound
			}
			message := denied.Message
			if reason, ok := denied.Fields["reason"].(string); ok && denied.Code == "FORBIDDEN" {
				message = "Subscription is " + reason
			}
			return nil, httpjson.Refused(status, kernel.Refuse(denied.Code, message))
		}
		// A managed catalog must never trigger the legacy fallback above.
		if errors.Is(err, ErrEndpointPreparation) || errors.Is(err, contract.ErrManagedOperatorCatalog) {
			return nil, httpjson.Refused(http.StatusServiceUnavailable, kernel.Refuse("ENDPOINT_PREPARATION_REQUIRED", "Endpoint preparation required"))
		}
		if err != nil {
			return nil, err
		}
		return &endpointsOutput{Body: result}, nil
	})
}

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
