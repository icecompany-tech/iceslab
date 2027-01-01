package app

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func regionalOperation() huma.Operation {
	return huma.Operation{
		OperationID: "changeRegionalPool", Method: http.MethodPost, Path: regionalPath, Tags: []string{"cascades"},
		Security:     []map[string][]string{{"OperatorCookie": {}}},
		Summary:      "Preview or queue a regional exit pool change",
		Description:  "Administrator session and matching Origin required. Apply the exact preview digest once. Queued means synchronization is pending. On conflict refresh the cascade before previewing again.",
		MaxBodyBytes: httpjson.BodyLimit,
		Responses: map[string]*huma.Response{
			"400": dedicatedPreviewError("Invalid regional pool request", "INVALID_REGIONAL_POOL"),
			"401": dedicatedPreviewError("Session required"),
			"403": dedicatedPreviewError("Administrator session and matching origin required"),
			"404": dedicatedPreviewError("Unknown cascade", "NOT_FOUND"),
			"409": dedicatedPreviewError("Stale or unavailable pool", "REGIONAL_POOL_CHANGED"),
			"413": dedicatedPreviewError("Request too large"),
			"415": dedicatedPreviewError("JSON required", "JSON_REQUIRED"),
			"429": dedicatedRateLimitError(),
			"500": dedicatedPreviewError("Unable to change regional pool", "INTERNAL_ERROR"),
			"503": dedicatedPreviewError("Session check unavailable"),
		},
	}
}

func regionalUUID() *huma.Schema {
	return &huma.Schema{Type: "string", Format: "uuid", Description: "Canonical nonzero lowercase UUID", Pattern: "^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$", Not: &huma.Schema{Enum: []any{"00000000-0000-0000-0000-000000000000"}}}
}

func regionalBody() *huma.RequestBody {
	shape := func(mode string) *huma.Schema {
		s := &huma.Schema{Type: "object", AdditionalProperties: false, Required: []string{"mode", "action", "directionId", "regionId", "nodeId"}, Properties: map[string]*huma.Schema{
			"mode": hostEnum(mode), "action": hostEnum("add", "remove"), "directionId": regionalUUID(), "regionId": regionalUUID(), "nodeId": regionalUUID(),
		}}
		if mode == "apply" {
			s.Required = append(s.Required, "expectedDigest")
			s.Properties["expectedDigest"] = &huma.Schema{Type: "string", Pattern: regionDigestPattern.String()}
		}
		return s
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{OneOf: []*huma.Schema{shape("preview"), shape("apply")}}}}}
}

func regionalResponse() *huma.Response {
	ids := &huma.Schema{Type: "array", Items: regionalUUID(), UniqueItems: true, MinItems: new(1)}
	schema := &huma.Schema{OneOf: []*huma.Schema{
		{Type: "object", AdditionalProperties: false, Required: []string{"status", "tag", "before", "after", "syncNodes", "digest"}, Properties: map[string]*huma.Schema{
			"status": hostEnum("preview"), "tag": hostInt(1, 255), "before": ids, "after": ids, "syncNodes": ids, "digest": {Type: "string", Pattern: regionDigestPattern.String()},
		}},
		{Type: "object", AdditionalProperties: false, Required: []string{"status"}, Properties: map[string]*huma.Schema{"status": hostEnum("queued")}},
	}}
	return &huma.Response{Description: "Current proposal or queued change", Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
