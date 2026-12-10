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

// ErrEndpointPreparation marks an outcome that the read-only comparison must
// leave to the authoritative service, including a first allocation of an AWG peer.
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

// The fallback is the authenticated Fastify route. Only an authorized read
// that explicitly needs preparation can delegate.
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
		if errors.Is(err, ErrEndpointPreparation) {
			return nil, httpjson.Refused(http.StatusServiceUnavailable, kernel.Refuse("ENDPOINT_PREPARATION_REQUIRED", "Endpoint preparation required"))
		}
		if err != nil {
			return nil, err
		}
		return &endpointsOutput{Body: result}, nil
	})
}
