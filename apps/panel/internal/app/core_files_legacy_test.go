package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func TestLegacyCoreFileIsGoneWithoutReflectingCredentials(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	registerLegacyCoreFiles(api)
	sha := strings.Repeat("a", 64)
	token := strings.Repeat("secret", 20)
	req := httptest.NewRequest(http.MethodGet, "/api/internal/core-files/"+sha+"/"+token, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("status=%d, want 410", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control=%q, want no-store", got)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "FRESH_INSTALL_DATA_REQUIRED" || strings.Contains(rec.Body.String(), sha) || strings.Contains(rec.Body.String(), token) {
		t.Fatal("legacy response reflected path credentials")
	}
}
