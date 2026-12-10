package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func registerUpdateHost(api huma.API, w *hostcreate.Writer) {
	type item struct {
		ID string `path:"id"`
	}
	op := huma.Operation{OperationID: "updateHost", Method: http.MethodPut, Path: "/api/hosts/{id}", Summary: "Update a host and its listening port", Tags: []string{"hosts"}}
	op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: "object"}}}}
	huma.Register(api, op, func(ctx context.Context, in *item) (*hostCreateReply, error) {
		id, ref := httpjson.ParseUUID("id", in.ID)
		if ref != nil {
			return nil, httpjson.Refused(400, ref)
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		if len(raw) == 0 {
			var c httpjson.Check
			c.Issue(httpjson.BodyTypeIssue("object", []any{}, httpjson.AbsentBody{}))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		patch, err := hostinput.ParseUpdate(raw)
		if err != nil {
			var bad *hostinput.ValidationError
			if errors.As(err, &bad) {
				out := createAnswer(400, "VALIDATION_ERROR", "Invalid input")
				out.Body["issues"] = bad.Issues
				return nil, out
			}
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		h, err := w.Update(ctx, id, in.ID, patch)
		if err != nil {
			var no *hostcreate.Refusal
			var core *fleet.CoreGateError
			switch {
			case errors.As(err, &no):
				return nil, &httpjson.Answer{Status: no.Status, Body: no.Body}
			case errors.As(err, &core):
				return nil, &httpjson.Answer{Status: 409, Body: core.Body}
			default:
				return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
			}
		}
		return &hostCreateReply{Body: h}, nil
	})
}
