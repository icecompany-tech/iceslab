package corereleases

import (
	"context"
	"errors"
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type rootWrite struct{ langInput }
type writeEntryOutput struct{ Body inventoryRow }
type pubInput struct {
	ID string `path:"id"`
}

func body(ctx context.Context, short bool) (any, error) {
	if short {
		b, _ := httpjson.ParsedJSON(ctx)
		if len(b) > 16*1024 {
			return nil, &httpjson.Answer{Status: 413, Body: obj{"error": "REQUEST_REJECTED", "message": "Request body is too large"}}
		}
	}
	v, ok := httpjson.ParsedBody(ctx)
	if !ok {
		return nil, answer(errors.New("body parser unavailable"))
	}
	return v, nil
}
func registerWriteOps(method, path, id string) huma.Operation {
	op := operation(method, path, id)
	op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object"}}}}
	return op
}

// RegisterWrites requires the authenticated role=admin group and the standard JSON parser.
func RegisterWrites(admin huma.API, s *Store) {
	registerImports(admin, s)
	op := registerWriteOps("POST", base, "createCoreCatalogEntry")
	op.DefaultStatus = 201
	op.Parameters = []*huma.Param{httpjson.StringParam("lang", false)}
	huma.Register(admin, op, func(ctx context.Context, in *rootWrite) (*writeEntryOutput, error) {
		l, e := locale(in.lang)
		if e != nil {
			return nil, answer(e)
		}
		v, e := body(ctx, false)
		if e != nil {
			return nil, e
		}
		out, e := s.CreateEntry(ctx, v, l)
		if e != nil {
			return nil, answer(e)
		}
		return &writeEntryOutput{Body: out}, nil
	})
	for _, r := range []struct{ m, k, id string }{{"PUT", "recommendation", "recommendManagedCore"}, {"PUT", "source", "setManagedCoreSource"}, {"PUT", "visibility", "setManagedCoreVisibility"}, {"POST", "custom", "saveManagedCoreLink"}} {
		huma.Register(admin, registerWriteOps(r.m, base+"/{catalogId}/"+r.k, r.id), func(ctx context.Context, in *catalogInput) (*objOutput, error) {
			if r.k != "custom" && !validID(in.CatalogID) {
				return nil, answer(invalid("catalogId"))
			}
			v, e := body(ctx, r.k == "custom")
			if e != nil {
				return nil, e
			}
			out, e := s.EditManaged(ctx, in.CatalogID, r.k, v)
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: out}, nil
		})
	}
	for _, r := range []struct{ m, k, id string }{{"PUT", "recommendation", "recommendHysteriaCore"}, {"PUT", "source", "setHysteriaSource"}, {"POST", "custom", "saveHysteriaDraft"}} {
		huma.Register(admin, registerWriteOps(r.m, base+"/hysteria/"+r.k, r.id), func(ctx context.Context, _ *emptyInput) (*objOutput, error) {
			v, e := body(ctx, r.k == "custom")
			if e != nil {
				return nil, e
			}
			out, e := s.EditHysteria(ctx, r.k, "", v)
			if e != nil {
				return nil, answer(e)
			}
			return &objOutput{Body: out}, nil
		})
	}
	huma.Register(admin, registerWriteOps("POST", base+"/hysteria/{id}/publish", "publishHysteriaCore"), func(ctx context.Context, in *pubInput) (*objOutput, error) {
		if _, bad := httpjson.ParseUUID("id", in.ID); bad != nil {
			return nil, answer(invalid("id"))
		}
		v, e := body(ctx, false)
		if e != nil {
			return nil, e
		}
		out, e := s.EditHysteria(ctx, "publish", in.ID, v)
		if e != nil {
			return nil, answer(e)
		}
		return &objOutput{Body: out}, nil
	})
}
