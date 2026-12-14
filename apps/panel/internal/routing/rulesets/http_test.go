package rulesets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type httpStore struct {
	savedID *uuid.UUID
	saved   Input
	calls   int
}

func (s *httpStore) List(context.Context) ([]RuleSet, error)         { return nil, nil }
func (s *httpStore) Get(context.Context, uuid.UUID) (RuleSet, error) { return RuleSet{}, ErrNotFound }
func (s *httpStore) Save(_ context.Context, id *uuid.UUID, in Input) (RuleSet, error) {
	s.calls++
	s.savedID = id
	s.saved = in
	return RuleSet{ID: uuid.New(), Name: in.Name, Kind: in.Kind, Source: in.Source, Entries: in.Entries, URL: in.URL, RefreshHours: in.RefreshHours}, nil
}
func (s *httpStore) Refresh(context.Context, uuid.UUID) (RuleSet, error) {
	return RuleSet{}, ErrNotFound
}
func (s *httpStore) Delete(context.Context, uuid.UUID) error { return ErrNotFound }

func TestRuleSetWritesReadParsedJSONBody(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("rulesets", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	store := &httpStore{}
	Register(api, store)

	body := `{"name":"ads","kind":"domain","source":"manual","entries":["domain:example.com"],"refreshHours":12}`
	request := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	if got := request(http.MethodPost, "/api/rule-sets"); got.Code != http.StatusCreated {
		t.Fatalf("POST status=%d body=%s", got.Code, got.Body.String())
	}
	if store.savedID != nil || store.saved.Name != "ads" || store.saved.Kind != "domain" || store.saved.Source != "manual" || len(store.saved.Entries) != 1 || store.saved.RefreshHours != 12 {
		t.Fatalf("POST parsed input=%+v id=%v", store.saved, store.savedID)
	}

	id := uuid.New()
	if got := request(http.MethodPut, "/api/rule-sets/"+id.String()); got.Code != http.StatusBadRequest || store.calls != 1 {
		t.Fatal("missing revision reached store")
	}
	body = body[:len(body)-1] + `,"expectedRevision":3}`
	if got := request(http.MethodPut, "/api/rule-sets/"+id.String()); got.Code != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", got.Code, got.Body.String())
	}
	if store.saved.ExpectedRevision == nil || *store.saved.ExpectedRevision != 3 || store.savedID == nil || *store.savedID != id || store.saved.Name != "ads" {
		t.Fatalf("PUT parsed input=%+v id=%v", store.saved, store.savedID)
	}
}

func TestRuleSetWriteRequestBodiesAndInvalidBody(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("rulesets-openapi", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	store := &httpStore{}
	Register(api, store)
	paths := api.OpenAPI().Paths
	for _, op := range []*huma.Operation{paths["/api/rule-sets"].Post, paths["/api/rule-sets/{id}"].Put} {
		if op == nil || op.RequestBody == nil || !op.RequestBody.Required {
			t.Fatal("write operation has no required request body")
		}
		media := op.RequestBody.Content["application/json"]
		if media == nil || media.Schema == nil {
			t.Fatal("write operation has no JSON schema")
		}
		for _, field := range []string{"name", "kind", "source", "entries", "refreshHours", "expectedRevision"} {
			if media.Schema.Properties[field] == nil {
				t.Fatalf("request body is missing %q", field)
			}
		}
	}

	bad := httptest.NewRequest(http.MethodPost, "/api/rule-sets", bytes.NewBufferString(`{"name":"ads","kind":"domain","source":"manual","entries":["bad\nentry"]}`))
	bad.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	callsBeforeInvalid := store.calls
	mux.ServeHTTP(res, bad)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid body status=%d body=%s", res.Code, res.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["detail"] != "Invalid domain entry at line 1" && response["message"] != "Invalid domain entry at line 1" {
		t.Fatalf("invalid body was not parsed by ruleset validator: %v", response)
	}
	if store.calls != callsBeforeInvalid {
		t.Fatal("invalid body reached the store")
	}
}
