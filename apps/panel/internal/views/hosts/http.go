package hosts

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listBody struct {
	Hosts []Host `json:"hosts"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Host
}

type freshnessOutput struct {
	Body Freshness
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, v *View) {
	huma.Register(api, huma.Operation{
		OperationID: "listHosts",
		Method:      http.MethodGet,
		Path:        "/api/hosts",
		Parameters: []*huma.Param{
			httpjson.StringParam("bindingId", false), httpjson.StringParam("profileId", false), httpjson.StringParam("nodeId", false),
		},
		Summary: "The hosts, with who they reach and the cascade hiding them",
		Tags:    []string{"hosts"},
	}, func(ctx context.Context, in *httpjson.Query) (*listOutput, error) {
		var check httpjson.Check
		f := catalog.HostFilter{
			BindingID: in.UUID(&check, "bindingId", false),
			ProfileID: in.UUID(&check, "profileId", false),
			NodeID:    in.UUID(&check, "nodeId", false),
		}
		if refusal := check.Refusal(); refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		list, err := v.List(ctx, f)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: listBody{Hosts: list}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getHost",
		Method:      http.MethodGet,
		Path:        "/api/hosts/{id}",
		Summary:     "One host",
		Tags:        []string{"hosts"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		h, err := v.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Host", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: h}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getHostFreshness",
		Method:      http.MethodGet,
		Path:        "/api/hosts/{id}/freshness",
		Summary:     "Who still holds the host's old link",
		Tags:        []string{"hosts"},
	}, func(ctx context.Context, in *oneInput) (*freshnessOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		f, err := v.Freshness(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			// This route answered its 404 with the code alone (hosts.routes.ts:91).
			return nil, &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{"error": r.Code}}
		}
		if err != nil {
			return nil, err
		}
		return &freshnessOutput{Body: f}, nil
	})
}
