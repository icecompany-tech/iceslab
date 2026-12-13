package namedoutbounds

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type listBody struct {
	Outbounds []Outbound `json:"outbounds"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Outbound
}

type readService interface {
	List(context.Context) ([]Outbound, error)
	Get(context.Context, uuid.UUID) (Outbound, error)
}

// forRestrictedReader mirrors the shallow object rest in forReader. The
// upstream password belongs to this route. Server keys are filtered separately
// by the shared reply transformer.
func forRestrictedReader(o Outbound) Outbound {
	switch config := o.Config.(type) {
	case map[string]any:
		if _, found := config["password"]; found {
			visible := maps.Clone(config)
			delete(visible, "password")
			o.Config = visible
		}
	case []any:
		// Object rest on a legacy array keeps its enumerable index properties.
		visible := make(map[string]any, len(config))
		for i, value := range config {
			visible[strconv.Itoa(i)] = value
		}
		o.Config = visible
	}
	return o
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, v readService) {
	huma.Register(api, huma.Operation{
		OperationID: "listNamedOutbounds",
		Method:      http.MethodGet,
		Path:        "/api/named-outbounds",
		Summary:     "The named outbounds, by name, with who stands on each",
		Tags:        []string{"named-outbounds"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		outbounds, err := v.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list named outbounds: %w", err)
		}
		if kernel.RestrictedReply(ctx) {
			outbounds = slices.Clone(outbounds)
			for i, outbound := range outbounds {
				outbounds[i] = forRestrictedReader(outbound)
			}
		}
		return &listOutput{Body: listBody{Outbounds: outbounds}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNamedOutbound",
		Method:      http.MethodGet,
		Path:        "/api/named-outbounds/{id}",
		Summary:     "One named outbound",
		Tags:        []string{"named-outbounds"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		outbound, err := v.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == routing.CodeNamedOutboundNotFound {
			return nil, httpjson.MissingID("Named outbound", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("read named outbound: %w", err)
		}
		if kernel.RestrictedReply(ctx) {
			outbound = forRestrictedReader(outbound)
		}
		return &oneOutput{Body: outbound}, nil
	})
}
