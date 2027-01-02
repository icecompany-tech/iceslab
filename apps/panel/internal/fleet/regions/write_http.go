package regions

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type writer interface {
	Create(context.Context, string, string) (fleet.SavedRegion, error)
	Update(context.Context, uuid.UUID, *string, *string) (fleet.SavedRegion, error)
	Delete(context.Context, uuid.UUID) error
}

type regionID struct {
	ID string `path:"id"`
}

type savedRegion struct{ Body fleet.SavedRegion }
type regionFields struct{ name, code *string }

// RegisterWrites adds directory edits to the authenticated API group that
// runs httpjson.ParseBody before scope checks.
func RegisterWrites(api huma.API, store writer) {
	huma.Register(api, huma.Operation{
		OperationID: "createRegion", Method: "POST", Path: ListPath, Summary: "Create a region",
		Tags: []string{"regions"}, DefaultStatus: 201, RequestBody: editSchema(true),
	}, func(ctx context.Context, _ *struct{}) (*savedRegion, error) {
		fields, refusal := readFields(ctx, true)
		if refusal != nil {
			return nil, refusal
		}
		row, err := store.Create(ctx, *fields.name, *fields.code)
		if err != nil {
			return nil, editError(err, fields)
		}
		return &savedRegion{Body: row}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "updateRegion", Method: "PUT", Path: ListPath + "/{id}", Summary: "Update a region",
		Tags: []string{"regions"}, RequestBody: editSchema(false),
	}, func(ctx context.Context, in *regionID) (*savedRegion, error) {
		id, refused := httpjson.ParseUUID("id", in.ID)
		if refused != nil {
			return nil, httpjson.Refused(400, refused)
		}
		fields, refusal := readFields(ctx, false)
		if refusal != nil {
			return nil, refusal
		}
		row, err := store.Update(ctx, id, fields.name, fields.code)
		if err != nil {
			return nil, editError(err, fields)
		}
		return &savedRegion{Body: row}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "deleteRegion", Method: "DELETE", Path: ListPath + "/{id}", Summary: "Delete a region",
		Tags: []string{"regions"}, DefaultStatus: 204,
	}, func(ctx context.Context, in *regionID) (*struct{}, error) {
		id, refused := httpjson.ParseUUID("id", in.ID)
		if refused != nil {
			return nil, httpjson.Refused(400, refused)
		}
		if err := store.Delete(ctx, id); err != nil {
			return nil, editError(err, regionFields{})
		}
		return nil, nil
	})
}

func editSchema(create bool) *huma.RequestBody {
	schema := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"name": {Type: "string", MinLength: new(1), MaxLength: new(64)},
		"code": {Type: "string", MinLength: new(1), MaxLength: new(16)},
	}}
	if create {
		schema.Required = []string{"name", "code"}
	}
	return &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}

func readFields(ctx context.Context, create bool) (regionFields, *httpjson.Answer) {
	body, parsed := httpjson.ParsedBody(ctx)
	if !parsed {
		return regionFields{}, internalError()
	}
	var check httpjson.Check
	object, ok := body.(map[string]any)
	if !ok {
		check.Issue(httpjson.BodyTypeIssue("object", []any{}, body))
		return regionFields{}, httpjson.Refused(400, check.Refusal())
	}
	field := func(name string, limit int) *string {
		v, set := object[name]
		if !set {
			if !create {
				return nil
			}
			v = httpjson.AbsentBody{}
		}
		s, ok := v.(string)
		if !ok {
			check.Issue(httpjson.BodyTypeIssue("string", []any{name}, v))
			return nil
		}
		check.Length(name, s, 1, limit)
		return &s
	}
	result := regionFields{name: field("name", 64), code: field("code", 16)}
	if r := check.Refusal(); r != nil {
		return regionFields{}, httpjson.Refused(400, r)
	}
	return result, nil
}

func internalError() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

func editError(err error, fields regionFields) *httpjson.Answer {
	var field string
	var value *string
	switch {
	case errors.Is(err, fleet.ErrRegionMissing):
		return &httpjson.Answer{Status: 404, Body: map[string]any{"error": "NOT_FOUND"}}
	case errors.Is(err, fleet.ErrRegionNameTaken):
		field, value = "name", fields.name
	case errors.Is(err, fleet.ErrRegionCodeTaken):
		field, value = "code", fields.code
	default:
		return internalError()
	}
	s := ""
	if value != nil {
		s = *value
	}
	return &httpjson.Answer{Status: 409, Body: map[string]any{
		"error": "CONFLICT", "field": field, "message": "Region " + field + " \"" + s + "\" is already taken",
	}}
}
