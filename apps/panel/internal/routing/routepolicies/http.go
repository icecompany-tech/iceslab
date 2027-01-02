package routepolicies

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"

	"github.com/danielgtaylor/huma/v2"
)

type listBody struct {
	Policies []Policy `json:"policies"`
}

type listOutput struct {
	Body listBody
}

// Register adds the module's routes.
func Register(api huma.API, s *Service) {
	huma.Register(api, huma.Operation{
		OperationID: "listRoutePolicies",
		Method:      http.MethodGet,
		Path:        "/api/route-policies",
		Summary:     "The route policies, by band",
		Tags:        []string{"route-policies"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		policies, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &listOutput{}
		out.Body.Policies = policies
		return out, nil
	})
}

// RegisterWrites attaches the three policy writes to the authenticated operator group.
func RegisterWrites(api huma.API, w *Writer) {
	const base = "/api/route-policies"
	type out struct{ Body Policy }
	type item struct {
		ID string `path:"id"`
	}
	name := &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(64)}
	list := &huma.Schema{Type: "array", MaxItems: new(512), Items: &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(253)}}
	op := func(id, method, path string, create bool) huma.Operation {
		o := huma.Operation{OperationID: id, Method: method, Path: path, Tags: []string{"route-policies"}}
		if method != "DELETE" {
			s := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{"name": name, "directDomains": list, "blockDomains": list}}
			if create {
				s.Required = []string{"name"}
				s.Properties["ordinal"] = &huma.Schema{Type: "integer", Minimum: new(1.0), Maximum: new(254.0)}
				o.DefaultStatus = 201
			}
			o.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: s}}}
		} else {
			o.DefaultStatus = 204
		}
		return o
	}
	save := func(ctx context.Context, id *uuid.UUID, raw string) (*out, error) {
		c, bad := edits.Read(ctx)
		if bad != nil {
			return nil, fmt.Errorf("read route policy: %w", bad)
		}
		in, bad := parseEdit(c, id == nil)
		if bad != nil {
			return nil, bad
		}
		row, err := w.save(ctx, id, raw, in)
		if err != nil {
			return nil, edits.Failure(err)
		}
		return &out{Body: row}, nil
	}
	huma.Register(api, op("createRoutePolicy", "POST", base, true), func(ctx context.Context, _ *struct{}) (*out, error) { return save(ctx, nil, "") })
	huma.Register(api, op("updateRoutePolicy", "PUT", base+"/{id}", false), func(ctx context.Context, in *item) (*out, error) {
		id, bad := httpjson.ParseUUID("id", in.ID)
		if bad != nil {
			return nil, fmt.Errorf("invalid route policy id: %w", httpjson.Refused(400, bad))
		}
		return save(ctx, &id, in.ID)
	})
	huma.Register(api, op("deleteRoutePolicy", "DELETE", base+"/{id}", false), func(ctx context.Context, in *item) (*struct{}, error) {
		id, bad := httpjson.ParseUUID("id", in.ID)
		if bad != nil {
			return nil, fmt.Errorf("invalid route policy id: %w", httpjson.Refused(400, bad))
		}
		if err := w.remove(ctx, id, in.ID); err != nil {
			return nil, edits.Failure(err)
		}
		return nil, nil
	})
}
