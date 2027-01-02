package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
)

const pageEndpoint = publicPagePath + "{token}"

// Keep this contract on the public listener. Registering the route on the
// operator API would change its authentication and expose the wrong origin.
func publicPageContract() *huma.OpenAPI {
	reg := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	view := reg.Schema(reflect.TypeFor[subpage.View](), true, "")
	missing := reg.Schema(reflect.TypeFor[missingPageData](), true, "")
	for _, model := range reg.Map() {
		for _, property := range model.Properties {
			// PageEndpoints and the stopped page both initialize the required lists.
			if property.Type == "array" {
				property.Nullable = false
			}
		}
	}
	reg.SchemaFromRef(missing.Ref).Properties["error"].Enum = []any{"NOT_FOUND"}
	active := *reg.SchemaFromRef(view.Ref)
	active.Required = append(slices.Clone(active.Required), "subUrl", "protocolSwitch")
	failure := func(code string) *huma.Schema {
		name := &huma.Schema{Type: "string"}
		if code != "" {
			name.Enum = []any{code}
		}
		return &huma.Schema{Type: "object", Required: []string{"error", "message"}, Properties: map[string]*huma.Schema{"error": name, "message": {Type: "string"}}}
	}
	denied := failure("HWID_LIMIT")
	denied.Required = append(denied.Required, "active", "limit")
	denied.Properties["active"] = &huma.Schema{Type: "integer"}
	denied.Properties["limit"] = &huma.Schema{Type: "integer"}
	get := &huma.Operation{OperationID: "getSubscriptionPage", Responses: map[string]*huma.Response{}}
	head := &huma.Operation{OperationID: "headSubscriptionPage", Responses: map[string]*huma.Response{}}
	add := func(code int, description string, schema *huma.Schema) {
		schema.PrecomputeMessages()
		headers := map[string]*huma.Param{
			"Cache-Control":   {Required: true, Schema: &huma.Schema{Type: "string", Enum: []any{"private, no-store"}}},
			"Referrer-Policy": {Required: true, Schema: &huma.Schema{Type: "string", Enum: []any{"no-referrer"}}},
		}
		headers["Vary"] = &huma.Param{Required: true, Schema: &huma.Schema{Type: "string"}}
		if code == 200 || code == 403 {
			headers["X-Hwid-Active"] = &huma.Param{Required: true, Schema: &huma.Schema{Type: "string", Pattern: `^[0-9]+/([0-9]+|unlimited)$`}}
		}
		if code == 200 {
			headers["Profile-Update-Interval"] = &huma.Param{Required: true, Schema: &huma.Schema{Type: "integer"}}
			headers["Subscription-Userinfo"] = &huma.Param{Required: true, Schema: &huma.Schema{Type: "string"}}
			for _, name := range []string{"Profile-Title", "Support-URL", "Announce"} {
				headers[name] = &huma.Param{Schema: &huma.Schema{Type: "string"}}
			}
		}
		if code == http.StatusServiceUnavailable {
			headers["Retry-After"] = &huma.Param{Required: true, Schema: &huma.Schema{Type: "integer", Minimum: new(1.0)}}
		}
		get.Responses[strconv.Itoa(code)] = &huma.Response{Description: description, Headers: headers, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
		head.Responses[strconv.Itoa(code)] = &huma.Response{Description: description, Headers: headers}
	}
	add(200, "Active subscription", &active)
	add(400, "Invalid token or query", failure(""))
	add(403, "Stopped subscription or device limit reached", &huma.Schema{OneOf: []*huma.Schema{view, denied}})
	add(404, "Unknown subscription or template", &huma.Schema{OneOf: []*huma.Schema{missing, failure("TEMPLATE_NOT_FOUND")}})
	add(503, "Subscription data unavailable", failure("SUBSCRIPTION_UNAVAILABLE"))
	var formats []any
	for _, format := range contract.FormatNames() {
		formats = append(formats, format)
	}
	path := &huma.PathItem{Get: get, Head: head, Parameters: []*huma.Param{
		{Name: "token", In: "path", Required: true, Schema: &huma.Schema{Type: "string", MinLength: new(8), MaxLength: new(128)}},
		{Name: "lang", In: "query", Schema: &huma.Schema{Type: "string", Enum: []any{"ru", "en"}}},
		{Name: "protocols", In: "query", Description: "Comma-separated protocol names", Schema: &huma.Schema{Type: "string", MaxLength: new(256)}},
		{Name: "topN", In: "query", Schema: &huma.Schema{Type: "integer", Minimum: new(1.0), Maximum: new(32.0)}},
		{Name: "format", In: "query", Schema: &huma.Schema{Type: "string", Enum: formats}},
		{Name: "template", In: "query", Schema: &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(64)}},
		{Name: "Accept-Language", In: "header", Schema: &huma.Schema{Type: "string"}},
		{Name: "X-Hwid", In: "header", Description: "Values longer than 255 UTF-16 code units are ignored.", Schema: &huma.Schema{Type: "string"}},
	}}
	return &huma.OpenAPI{OpenAPI: "3.1.0", Info: &huma.Info{Title: "IceSLab subscription page", Version: "1.0.0"}, Components: &huma.Components{Schemas: reg}, Paths: map[string]*huma.PathItem{pageEndpoint: path}}
}

func TestPublicPageOpenAPIIsCommitted(t *testing.T) {
	const path = "../../api/subscription-v1-openapi.json"
	b, err := json.MarshalIndent(publicPageContract(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err = os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, want) {
		t.Fatal("public subscription contract changed, review the diff with UPDATE_GOLDEN=1")
	}
}

func checkPageResponse(t *testing.T, doc *huma.OpenAPI, code int, body []byte) {
	t.Helper()
	resp := doc.Paths[pageEndpoint].Get.Responses[strconv.Itoa(code)]
	if resp == nil {
		t.Fatalf("undocumented subscription status %d", code)
	}
	var data any
	if err := json.Unmarshal(body, &data); err != nil {
		t.Fatal(err)
	}
	result := new(huma.ValidateResult)
	huma.Validate(doc.Components.Schemas, resp.Content["application/json"].Schema, new(huma.PathBuffer), huma.ModeReadFromServer, data, result)
	if len(result.Errors) != 0 {
		t.Fatalf("unexpected subscription JSON for %d (%d validation errors)", code, len(result.Errors))
	}
}

func TestPublicPageRejectsIncompleteResponses(t *testing.T) {
	doc := publicPageContract()
	for _, tc := range []struct {
		code string
		body string
	}{
		{"200", `{"brandTitle":"fixture","lang":"en","user":{"username":"anonymous","status":"active","expireAt":null,"trafficLimitBytes":null,"trafficUsedBytes":0},"protocols":[],"carriedFormats":[],"subUrl":"https://example.test/"}`},
		{"403", `{"error":"HWID_LIMIT","message":"limit","active":2}`},
		{"404", `{"error":"NOT_FOUND","brandTitle":"fixture","lang":"en","user":{}}`},
	} {
		var data any
		if err := json.Unmarshal([]byte(tc.body), &data); err != nil {
			t.Fatal(err)
		}
		result := new(huma.ValidateResult)
		schema := doc.Paths[pageEndpoint].Get.Responses[tc.code].Content["application/json"].Schema
		huma.Validate(doc.Components.Schemas, schema, new(huma.PathBuffer), huma.ModeReadFromServer, data, result)
		if len(result.Errors) == 0 {
			t.Fatalf("invalid %s response accepted", tc.code)
		}
	}
}
