package tokens

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestTokenRightsOmitted(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("token validation", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	Register(api, api, nil)
	for _, tc := range []struct {
		name, body string
	}{
		{"name_only", `{"name":"fixture"}`},
		{"empty_scope", `{"name":"fixture","scopes":[]}`},
		{"null_scope", `{"name":"fixture","scopes":null}`},
		{"selection_without_scope", `{"name":"fixture","operations":["GET /api/regions"]}`},
		{"empty_selection_without_scope", `{"name":"fixture","operations":[]}`},
		{"null_selection_without_scope", `{"name":"fixture","operations":null}`},
		{"invalid_method", `{"name":"fixture","scopes":["*"],"operations":["HEAD /api/regions"]}`},
		{"concrete_path", `{"name":"fixture","scopes":["*"],"operations":["GET /api/nodes/123"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{AdminID: "00000000-0000-0000-0000-000000000001"})
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/api-tokens", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			var body map[string]json.RawMessage
			if res.Code != http.StatusBadRequest || json.Unmarshal(res.Body.Bytes(), &body) != nil ||
				string(body["error"]) != `"VALIDATION_ERROR"` || body["token"] != nil {
				t.Fatalf("expected validation refusal, got status %d and code %s", res.Code, body["error"])
			}
		})
	}
}

func TestTokenRightsValidEditsAndGrants(t *testing.T) {
	const op = "GET /api/regions"
	for _, tc := range []struct {
		name, body         string
		create             bool
		scopes, operations []string
		setOperations      bool
		get, head, write   bool
	}{
		{"explicit_full", `{"name":"fixture","scopes":["*"]}`, true, []string{"*"}, nil, false, true, true, true},
		{"scoped_null", `{"name":"fixture","scopes":["regions:read"],"operations":null}`, true, []string{"regions:read"}, nil, true, true, true, false},
		{"scoped_empty", `{"name":"fixture","scopes":["regions:read"],"operations":[]}`, true, []string{"regions:read"}, []string{}, true, false, false, false},
		{"selected_full", `{"name":"fixture","scopes":["*"],"operations":["GET /api/regions"]}`, true, []string{"*"}, []string{op}, true, true, false, false},
		{"scope_still_required", `{"name":"fixture","scopes":["nodes:read"],"operations":["GET /api/regions"]}`, true, []string{"nodes:read"}, []string{op}, true, false, false, false},
		{"rename_legacy", `{"name":"fixture","expectedRevision":2}`, false, nil, nil, false, true, true, true},
		{"selection_only_edit", `{"expectedRevision":2,"operations":["GET /api/regions"]}`, false, nil, []string{op}, true, true, false, false},
		{"clear_selection_edit", `{"expectedRevision":2,"operations":null}`, false, nil, nil, true, true, true, true},
		{"empty_selection_edit", `{"expectedRevision":2,"operations":[]}`, false, nil, []string{}, true, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got edit
			var rejected *httpjson.Answer
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("token edit", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			huma.Register(api, huma.Operation{OperationID: "validateToken", Method: http.MethodPost, Path: "/token"}, func(ctx context.Context, _ *struct{}) (*struct{}, error) {
				got, rejected = readEdit(ctx, tc.create)
				return nil, nil
			})
			req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			mux.ServeHTTP(httptest.NewRecorder(), req)
			if rejected != nil || !slices.Equal(got.scopes, tc.scopes) || (got.scopes == nil) != (tc.scopes == nil) ||
				!slices.Equal(got.operations, tc.operations) || (got.operations == nil) != (tc.operations == nil) ||
				got.setOperations != tc.setOperations || (!tc.create && got.revision != 2) {
				t.Fatalf("incorrect edit: %+v, rejected=%v", got, rejected)
			}
			grant := kernel.Principal{Token: &kernel.TokenGrant{Scopes: got.scopes, Operations: got.operations}}
			for _, method := range []struct {
				method string
				allow  bool
			}{{"GET", tc.get}, {"HEAD", tc.head}, {"POST", tc.write}} {
				if _, refused := auth.AuthorizeRoute(grant, method.method, "/api/regions"); (refused == nil) != method.allow {
					t.Fatalf("%s authorization: %v", method.method, refused)
				}
			}
		})
	}
}

func TestTokenCreateSchemaRequiresScopes(t *testing.T) {
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("token schema", "test"))
	Register(api, api, nil)
	path := api.OpenAPI().Paths["/api/api-tokens"].Post
	body := path.RequestBody.Content["application/json"].Schema
	if !slices.Contains(body.Required, "scopes") || body.Properties["scopes"].MinItems == nil || *body.Properties["scopes"].MinItems != 1 {
		t.Fatal("token creation schema must require at least one scope")
	}
	path = api.OpenAPI().Paths["/api/api-tokens/{id}"].Put
	if slices.Contains(path.RequestBody.Content["application/json"].Schema.Required, "scopes") {
		t.Fatal("token update schema must allow scope omission")
	}
}

func TestTokenStoreRejectsEmptyScopesBeforeWriting(t *testing.T) {
	s := &Store{}
	for _, scopes := range [][]string{nil, {}} {
		created, refused, err := s.create(t.Context(), uuid.Nil, edit{name: new("fixture"), scopes: scopes})
		if err != nil || refused == nil || refused.Status != http.StatusBadRequest || created.Token != "" {
			t.Fatalf("empty scopes did not fail before issuance: refused=%v err=%v", refused, err)
		}
	}
}
