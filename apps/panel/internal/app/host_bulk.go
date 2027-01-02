package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type bulkRequest struct {
	Items     []json.RawMessage `json:"items"`
	PortRange *struct {
		Start int `json:"start"`
		End   int `json:"end"`
	} `json:"portRange,omitempty"`
	PlanHash string `json:"planHash,omitempty"`
}

type bulkPlanReply struct{ Body hostcreate.BulkPlan }
type bulkCreateReply struct {
	Body struct {
		Items []hostcreate.BulkResult `json:"items"`
	}
}

func registerBulkHosts(api huma.API, w bulkHostCreator) {
	preview := huma.Operation{OperationID: "previewBulkHosts", Method: http.MethodPost, Path: "/api/hosts/bulk/preview", DefaultStatus: http.StatusOK, Summary: "Preview bulk host creation", Tags: []string{"hosts"}}
	huma.Register(api, preview, func(ctx context.Context, _ *struct{}) (*bulkPlanReply, error) {
		req, err := parseBulkRequest(ctx, false)
		if err != nil {
			return nil, err
		}
		plan, err := w.BulkPreview(ctx, req.items, req.rng)
		if err != nil {
			return nil, bulkAnswer(err)
		}
		return &bulkPlanReply{Body: plan}, nil
	})
	if path := api.OpenAPI().Paths["/api/hosts/bulk/preview"]; path != nil && path.Post != nil {
		path.Post = documentNodeWrite(path.Post, bulkRequestBody(false))
	}

	apply := huma.Operation{OperationID: "createBulkHosts", Method: http.MethodPost, Path: "/api/hosts/bulk", DefaultStatus: http.StatusCreated, Summary: "Create hosts in one transaction", Tags: []string{"hosts"}}
	huma.Register(api, apply, func(ctx context.Context, _ *struct{}) (*bulkCreateReply, error) {
		req, err := parseBulkRequest(ctx, true)
		if err != nil {
			return nil, err
		}
		if actor, ok := bulkActor(ctx); ok {
			ctx = hostcreate.WithBulkActor(ctx, actor)
		}
		rows, err := w.BulkCreate(ctx, req.items, req.rng, req.hash)
		if err != nil {
			return nil, bulkAnswer(err)
		}
		return &bulkCreateReply{Body: struct {
			Items []hostcreate.BulkResult `json:"items"`
		}{Items: rows}}, nil
	})
	if path := api.OpenAPI().Paths["/api/hosts/bulk"]; path != nil && path.Post != nil {
		path.Post = documentNodeWrite(path.Post, bulkRequestBody(true))
	}
}

func bulkActor(ctx context.Context) (string, bool) {
	p, ok := kernel.ActingPrincipal(ctx)
	if !ok {
		return "", false
	}
	if p.Token != nil && p.Token.ID != "" {
		return "token:" + p.Token.ID, true
	}
	if p.AdminID != "" {
		return "admin:" + p.AdminID, true
	}
	return "", false
}

type parsedBulkRequest struct {
	items []hostcreate.BulkInput
	rng   hostcreate.BulkRange
	hash  string
}

func parseBulkRequest(ctx context.Context, apply bool) (parsedBulkRequest, error) {
	raw, ok := httpjson.ParsedJSON(ctx)
	if !ok || len(raw) == 0 {
		return parsedBulkRequest{}, createAnswer(http.StatusBadRequest, "VALIDATION_ERROR", "Invalid input")
	}
	var body bulkRequest
	if err := json.Unmarshal(raw, &body); err != nil || len(body.Items) == 0 || len(body.Items) > hostcreate.MaxBulkItems {
		return parsedBulkRequest{}, createAnswer(http.StatusBadRequest, "INVALID_ITEMS", "items must contain 1 to 64 entries")
	}
	rng := hostcreate.BulkRange{}
	if body.PortRange != nil {
		rng.Start, rng.End = body.PortRange.Start, body.PortRange.End
	}
	if apply && body.PlanHash == "" {
		return parsedBulkRequest{}, createAnswer(http.StatusBadRequest, "BULK_PLAN_REQUIRED", "planHash is required")
	}
	items := make([]hostcreate.BulkInput, 0, len(body.Items))
	for i, item := range body.Items {
		in, err := parseBulkItem(item)
		if err != nil {
			return parsedBulkRequest{}, createAnswer(http.StatusBadRequest, "VALIDATION_ERROR", "Invalid input")
		}
		items = append(items, hostcreate.BulkInput{Index: i, Input: in})
	}
	return parsedBulkRequest{items: items, rng: rng, hash: body.PlanHash}, nil
}

func parseBulkItem(raw []byte) (hostinput.Create, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return hostinput.Create{}, errors.New("bulk item must be an object")
	}
	_, binding := fields["bindingId"]
	_, profile := fields["profileId"]
	_, node := fields["nodeId"]
	if binding && (profile || node) {
		return hostinput.Create{}, errors.New("bindingId cannot be combined with profileId or nodeId")
	}
	_, explicitPort := fields["port"]
	if !binding {
		if !explicitPort {
			fields["port"] = json.RawMessage("1")
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return hostinput.Create{}, errors.New("invalid bulk item")
	}
	in, err := hostinput.Parse(normalized)
	if err != nil {
		return hostinput.Create{}, fmt.Errorf("parse bulk item: %w", err)
	}
	if !binding {
		if !explicitPort {
			in.Port = nil
		}
	}
	return in, nil
}

func bulkAnswer(err error) error {
	var b *hostcreate.BulkError
	if errors.As(err, &b) {
		body := map[string]any{"code": b.Code, "error": b.Code, "message": b.Message}
		if b.Index != nil {
			body["index"] = *b.Index
		}
		return &httpjson.Answer{Status: b.Status, Body: body}
	}
	var refused *hostcreate.Refusal
	if errors.As(err, &refused) {
		return &httpjson.Answer{Status: refused.Status, Body: refused.Body}
	}
	return createAnswer(http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error")
}

func bulkRequestBody(apply bool) *huma.RequestBody {
	item := &huma.Schema{Type: "object", Properties: hostWriteFields(false), AnyOf: []*huma.Schema{
		{Required: []string{"bindingId"}},
		{Required: []string{"profileId", "nodeId"}},
	}}
	minItems, maxItems := 1, hostcreate.MaxBulkItems
	outer := &huma.Schema{Type: "object", Required: []string{"items"}, Properties: map[string]*huma.Schema{
		"items":     {Type: "array", MinItems: &minItems, MaxItems: &maxItems, Items: item},
		"portRange": {Type: "object", Properties: map[string]*huma.Schema{"start": hostInt(1024, 65535), "end": hostInt(1024, 65535)}},
	}}
	if apply {
		outer.Properties["planHash"] = hostText(64, 64, false)
		outer.Required = append(outer.Required, "planHash")
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: outer}}}
}
