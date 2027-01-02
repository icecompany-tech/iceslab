package edits

import (
	"context"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type Routes[T any] struct {
	Path, Item string
	Body       func(create bool) *huma.Schema
	CheckID    func(raw string) error
	Save       func(context.Context, *uuid.UUID, string, *Input) (T, error)
	Remove     func(context.Context, uuid.UUID, string) error
}

func Register[T any](api huma.API, r Routes[T]) {
	type byID struct {
		ID string `path:"id"`
	}
	type answer struct{ Body T }
	op := func(verb, method, path string, create bool) huma.Operation {
		o := huma.Operation{OperationID: verb + r.Item, Method: method, Path: "/api/" + r.Path + path, Tags: []string{r.Path}}
		if method != "DELETE" {
			o.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: r.Body(create)}}}
		}
		if create {
			o.DefaultStatus = 201
		}
		if method == "DELETE" {
			o.DefaultStatus = 204
		}
		return o
	}
	idOf := func(raw string) (uuid.UUID, *httpjson.Answer) {
		if r.CheckID != nil {
			if err := r.CheckID(raw); err != nil {
				return uuid.Nil, Failure(err)
			}
		}
		id, bad := httpjson.ParseUUID("id", raw)
		if bad != nil {
			return uuid.Nil, httpjson.Refused(400, bad)
		}
		return id, nil
	}
	save := func(ctx context.Context, id *uuid.UUID, raw string) (*answer, error) {
		in, bad := Read(ctx)
		if bad != nil {
			return nil, bad
		}
		row, err := r.Save(ctx, id, raw, in)
		if err != nil {
			return nil, Failure(err)
		}
		return &answer{Body: row}, nil
	}
	huma.Register(api, op("create", "POST", "", true), func(ctx context.Context, _ *struct{}) (*answer, error) { return save(ctx, nil, "") })
	huma.Register(api, op("update", "PUT", "/{id}", false), func(ctx context.Context, in *byID) (*answer, error) {
		id, bad := idOf(in.ID)
		if bad != nil {
			return nil, bad
		}
		return save(ctx, &id, in.ID)
	})
	huma.Register(api, op("delete", "DELETE", "/{id}", false), func(ctx context.Context, in *byID) (*struct{}, error) {
		id, bad := idOf(in.ID)
		if bad != nil {
			return nil, bad
		}
		if err := r.Remove(ctx, id, in.ID); err != nil {
			return nil, Failure(err)
		}
		return nil, nil
	})
}
