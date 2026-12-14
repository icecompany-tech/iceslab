package corereleases

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestCoreWriteOpenAPIUsesParserContracts(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("core-releases", "test"))
	RegisterWrites(api, nil)
	paths := api.OpenAPI().Paths
	want := []struct {
		id, method, path string
		required         []string
	}{
		{"createCoreCatalogEntry", http.MethodPost, "/api/core-releases", []string{"name", "adapter", "source"}},
		{"recommendManagedCore", http.MethodPut, "/api/core-releases/{catalogId}/recommendation", []string{"version"}},
		{"setManagedCoreSource", http.MethodPut, "/api/core-releases/{catalogId}/source", []string{"repository", "enabled", "prereleases", "intervalHours", "arches"}},
		{"setManagedCoreVisibility", http.MethodPut, "/api/core-releases/{catalogId}/visibility", []string{"version", "visibility"}},
		{"saveManagedCoreLink", http.MethodPost, "/api/core-releases/{catalogId}/custom", []string{"version", "arch", "url", "sha256", "visibility"}},
		{"recommendHysteriaCore", http.MethodPut, "/api/core-releases/hysteria/recommendation", []string{"label"}},
		{"setHysteriaSource", http.MethodPut, "/api/core-releases/hysteria/source", []string{"repository", "enabled", "prereleases", "autoPublish", "intervalHours"}},
		{"saveHysteriaDraft", http.MethodPost, "/api/core-releases/hysteria/custom", []string{"label", "version", "files", "publish"}},
		{"publishHysteriaCore", http.MethodPost, "/api/core-releases/hysteria/{id}/publish", []string{"revision"}},
		{"registerCoreDownload", http.MethodPost, "/api/core-releases/{catalogId}/download", nil},
		{"retryCoreDownload", http.MethodPost, "/api/core-releases/{catalogId}/retry", []string{"version", "arch"}},
	}
	for _, tc := range want {
		t.Run(tc.id, func(t *testing.T) {
			item := paths[tc.path]
			if item == nil {
				t.Fatalf("missing path %s", tc.path)
			}
			var op *huma.Operation
			if tc.method == http.MethodPost {
				op = item.Post
			} else {
				op = item.Put
			}
			if op == nil || op.OperationID != tc.id || op.RequestBody == nil || !op.RequestBody.Required {
				t.Fatalf("operation body not documented: %#v", op)
			}
			schema := op.RequestBody.Content["application/json"].Schema
			if schema == nil {
				t.Fatal("missing JSON schema")
			}
			if tc.id == "registerCoreDownload" {
				if len(schema.OneOf) != 2 {
					t.Fatalf("download contract is not a union: %#v", schema)
				}
				return
			}
			if len(schema.Required) != len(tc.required) {
				t.Fatalf("required=%v want=%v", schema.Required, tc.required)
			}
			for _, field := range tc.required {
				if schema.Properties[field] == nil {
					t.Fatalf("required field %q missing from schema", field)
				}
			}
			if len(schema.Properties) == 0 {
				t.Fatal("generic object schema remained")
			}
		})
	}
}

func TestCoreWritePOSTUsesParsedBodyAfterRegistration(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("core-releases-parser", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	RegisterWrites(api, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/core-releases", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	if bytes.Contains(res.Body.Bytes(), []byte("request body is required")) {
		t.Fatal("Huma consumed the body before the ParseBody middleware")
	}
}
