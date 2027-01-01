package coreinstall

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestCreateOpenAPIRequestBodyDocumentsReleaseRecipeUnion(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("coreinstall-openapi", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	RegisterCreate(api, nil)
	op := api.OpenAPI().Paths["/api/nodes/{nodeId}/core-installations"].Post
	if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
		t.Fatal("create operation has no required request body")
	}
	schema := op.RequestBody.Content["application/json"].Schema
	if schema == nil || len(schema.OneOf) != 2 {
		t.Fatalf("create body union=%#v", schema)
	}
	for _, branch := range schema.OneOf {
		if branch.AdditionalProperties != false || branch.Properties["engine"] == nil || branch.Properties["requestId"] == nil || branch.Properties["confirmed"] == nil {
			t.Fatalf("incomplete branch schema: %#v", branch)
		}
	}
	if schema.OneOf[0].Properties["release"] == nil || schema.OneOf[0].Properties["recipe"] != nil {
		t.Fatal("release branch is not exclusive")
	}
	if schema.OneOf[1].Properties["recipe"] == nil || schema.OneOf[1].Properties["release"] != nil {
		t.Fatal("recipe branch is not exclusive")
	}
}

func TestCreateHTTPParserAcceptsReleaseAndRecipeOnly(t *testing.T) {
	nodeID := uuid.New()
	var seen []BinaryRequest
	creator := func(_ context.Context, gotNode uuid.UUID, req BinaryRequest, _ kernel.Principal) (Record, error) {
		seen = append(seen, req)
		return Record{NodeID: gotNode, Operation: Operation{ID: uuid.NewString(), Engine: req.Engine, Status: Queued}}, nil
	}
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("coreinstall-parser", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	RegisterCreate(api, creator)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+nodeID.String()+"/core-installations", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(kernel.WithPrincipal(req.Context(), kernel.Principal{AdminID: "fixture"}))
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	requestID := uuid.NewString()
	if got := post(`{"engine":"xray","release":"1.2.3","requestId":"` + requestID + `","confirmed":true}`); got.Code != http.StatusAccepted {
		t.Fatalf("release status=%d body=%s", got.Code, got.Body.String())
	}
	if got := post(`{"engine":"hysteria","recipe":{"listenPort":443},"requestId":"` + uuid.NewString() + `","confirmed":true}`); got.Code != http.StatusAccepted {
		t.Fatalf("recipe status=%d body=%s", got.Code, got.Body.String())
	}
	if len(seen) != 2 || seen[0].Release != "1.2.3" || len(seen[0].Recipe) != 0 || seen[1].Release != "" || len(seen[1].Recipe) == 0 {
		t.Fatalf("parsed requests=%#v", seen)
	}
	if got := post(`{"engine":"xray","release":"1.2.3","recipe":{},"requestId":"` + uuid.NewString() + `","confirmed":true}`); got.Code != http.StatusBadRequest {
		t.Fatalf("release+recipe status=%d", got.Code)
	}
	if got := post(`{"engine":"xray","release":"1.2.3","requestId":"` + uuid.NewString() + `","confirmed":false}`); got.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed status=%d", got.Code)
	}
}
