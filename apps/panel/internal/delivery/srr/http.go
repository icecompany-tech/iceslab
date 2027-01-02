// Package srr manages the ordered User-Agent rules used by subscription delivery.
package srr

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type byID struct {
	ID string `path:"id"`
}
type oneOutput struct{ Body rule }
type listOutput struct {
	Body struct {
		Rules []rule `json:"rules"`
	}
}
type orderOutput struct{ Body ruleOrder }
type testOutput struct {
	Body struct {
		Format    *string `json:"format"`
		UserAgent string  `json:"userAgent"`
	}
}

const basePath = "/api/srr"

func internalError() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}
func matcherUnavailable() *httpjson.Answer {
	return &httpjson.Answer{Status: 503, Body: map[string]any{"error": "SERVICE_UNAVAILABLE", "message": "User-Agent rule evaluation unavailable"}}
}
func saveRefusal(err error) *httpjson.Answer {
	var r *kernel.Refusal
	if !errors.As(err, &r) {
		return internalError()
	}
	status := 400
	switch r.Code {
	case "NOT_FOUND":
		status = 404
	case "CONFLICT":
		status = 409
	}
	return httpjson.Refused(status, r)
}

func requestSchema(id string) *huma.RequestBody {
	text := func(limit int) *huma.Schema {
		return &huma.Schema{Type: "string", MinLength: new(1), MaxLength: &limit}
	}
	var properties map[string]*huma.Schema
	var required []string
	switch id {
	case "createSubscriptionRule", "updateSubscriptionRule":
		formats := delivery.FormatNames()
		allowed := make([]any, len(formats))
		for i, v := range formats {
			allowed[i] = v
		}
		template := text(64)
		template.Nullable = true
		properties = map[string]*huma.Schema{
			"name": text(64), "uaPattern": text(512), "format": {Type: "string", Enum: allowed},
			"priority": {Type: "integer", Minimum: new(0.0), Maximum: new(float64(highestPriority))}, "enabled": {Type: "boolean"}, "templateName": template,
		}
		if id == "createSubscriptionRule" {
			required = []string{"name", "uaPattern", "format"}
		}
	case "reorderSubscriptionRules":
		order := &huma.Schema{Type: "array", MaxItems: new(highestPriority + 1), UniqueItems: true, Items: &huma.Schema{Type: "string", Format: "uuid"}}
		properties = map[string]*huma.Schema{"expectedIds": order, "ids": order}
		required = []string{"expectedIds", "ids"}
	case "testSubscriptionRules":
		properties = map[string]*huma.Schema{"userAgent": text(512)}
		required = []string{"userAgent"}
	default:
		return nil
	}
	return &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object", Properties: properties, Required: required}}}}
}

func operation(id, method, path, summary string) huma.Operation {
	return huma.Operation{OperationID: id, Method: method, Path: basePath + path, Summary: summary, Tags: []string{"srr"}, RequestBody: requestSchema(id)}
}

// Register attaches all actions to the operator group with normal auth, scope and body middleware.
func Register(api huma.API, store *Store) {
	huma.Register(api, operation("listSubscriptionRules", "GET", "", "List subscription response rules"), func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		rows, err := store.list(ctx)
		if err != nil {
			return nil, internalError()
		}
		out := &listOutput{}
		out.Body.Rules = rows
		return out, nil
	})
	create := operation("createSubscriptionRule", "POST", "", "Create a subscription response rule")
	create.DefaultStatus = 201
	huma.Register(api, create, func(ctx context.Context, _ *struct{}) (*oneOutput, error) {
		fields, refusal := readFields(ctx)
		if refusal != nil {
			return nil, refusal
		}
		input, refusal := fields.edit(true)
		if refusal != nil {
			return nil, refusal
		}
		r, err := store.save(ctx, nil, input)
		if err != nil {
			return nil, saveRefusal(err)
		}
		return &oneOutput{Body: r}, nil
	})
	huma.Register(api, operation("updateSubscriptionRule", "PUT", "/{id}", "Update a subscription response rule"), func(ctx context.Context, in *byID) (*oneOutput, error) {
		id, bad := httpjson.ParseUUID("id", in.ID)
		if bad != nil {
			return nil, httpjson.Refused(400, bad)
		}
		fields, refusal := readFields(ctx)
		if refusal != nil {
			return nil, refusal
		}
		input, refusal := fields.edit(false)
		if refusal != nil {
			return nil, refusal
		}
		r, err := store.save(ctx, &id, input)
		if err != nil {
			return nil, saveRefusal(err)
		}
		return &oneOutput{Body: r}, nil
	})
	del := operation("deleteSubscriptionRule", "DELETE", "/{id}", "Delete a subscription response rule")
	del.DefaultStatus = 204
	huma.Register(api, del, func(ctx context.Context, in *byID) (*struct{}, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(400, refusal)
		}
		if err := store.remove(ctx, id); err != nil {
			return nil, saveRefusal(err)
		}
		return nil, nil
	})
	huma.Register(api, operation("reorderSubscriptionRules", "PUT", "/reorder", "Reorder subscription response rules"), func(ctx context.Context, _ *struct{}) (*orderOutput, error) {
		fields, refusal := readFields(ctx)
		if refusal != nil {
			return nil, refusal
		}
		expected, ids, refusal := fields.orders()
		if refusal != nil {
			return nil, refusal
		}
		result, err := store.reorder(ctx, expected, ids)
		if err != nil {
			return nil, internalError()
		}
		if result.Error != "" {
			status := 409
			if result.Error == "SRR_FALLBACK_LAST" {
				status = 400
			}
			return nil, &httpjson.Answer{Status: status, Body: map[string]any{"error": result.Error, "ids": result.IDs}}
		}
		return &orderOutput{Body: result}, nil
	})
	huma.Register(api, operation("testSubscriptionRules", "POST", "/test", "Test an example User-Agent"), func(ctx context.Context, _ *struct{}) (*testOutput, error) {
		fields, refusal := readFields(ctx)
		if refusal != nil {
			return nil, refusal
		}
		ua := fields.text("userAgent", 512, true, false)
		if refusal = fields.failure(); refusal != nil {
			return nil, refusal
		}
		rows, err := store.list(ctx)
		if err != nil {
			return nil, internalError()
		}
		out := &testOutput{}
		out.Body.UserAgent = *ua
		for _, r := range rows {
			if !r.Enabled {
				continue
			}
			ok, err := mirror.TestRule(r.Pattern, *ua)
			if err != nil {
				return nil, matcherUnavailable()
			}
			if ok {
				out.Body.Format = &r.Format
				break
			}
		}
		return out, nil
	})
}
