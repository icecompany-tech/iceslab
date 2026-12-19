package cors_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/cors"
)

const panel = "https://panel.example.com"

func serve(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	cors.New([]string{panel}).Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})).ServeHTTP(w, r)
	return w
}

func TestAnAnswerCarriesTheHeaders(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	w := serve(r)
	if w.Code != http.StatusTeapot || w.Header().Get("Vary") != "Origin" ||
		w.Header().Get("Access-Control-Allow-Credentials") != "true" ||
		w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("no origin: %d %v", w.Code, w.Header())
	}
	r = httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("Origin", panel)
	if got := serve(r).Header().Get("Access-Control-Allow-Origin"); got != panel {
		t.Fatalf("listed origin: %q", got)
	}
	r = httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("Origin", panel+".evil.test")
	if got := serve(r).Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("other origin: %q", got)
	}
}

func TestAPreflight(t *testing.T) {
	r := httptest.NewRequest(http.MethodOptions, "/x", nil)
	r.Header.Set("Origin", panel)
	r.Header.Set("Access-Control-Request-Method", "PUT")
	r.Header.Set("Access-Control-Request-Headers", "authorization")
	w := serve(r)
	if w.Code != http.StatusNoContent ||
		w.Header().Get("Access-Control-Allow-Methods") != "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS" ||
		w.Header().Get("Access-Control-Allow-Headers") != "authorization" ||
		w.Header().Get("Vary") != "Origin, Access-Control-Request-Headers" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

func TestAnOptionsThatIsNoPreflightIsRefused(t *testing.T) {
	w := serve(httptest.NewRequest(http.MethodOptions, "/x", nil))
	if w.Code != http.StatusBadRequest || w.Body.String() != "Invalid Preflight Request" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
