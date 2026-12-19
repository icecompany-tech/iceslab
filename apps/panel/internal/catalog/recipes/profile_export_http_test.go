package recipes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

type exportHTTPReader struct {
	rows []catalog.Profile
	err  error
}

func (r exportHTTPReader) List(_ context.Context, f catalog.ProfileFilter) ([]catalog.Profile, error) {
	if r.err != nil {
		return nil, r.err
	}
	for _, row := range r.rows {
		if f.ProfileID != nil && row.ID == *f.ProfileID {
			return []catalog.Profile{row}, nil
		}
	}
	return nil, nil
}

func TestRegisterProfileRecipeHTTPFixture(t *testing.T) {
	id := uuid.New()
	secret := `{"security":"reality","realityPrivateKey":"do-not-export","subprotocol":"vless"}`
	profile := catalog.Profile{ID: id, Name: "Fixture profile", Protocol: "xray", Description: nil, Config: json.RawMessage(secret)}
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("recipes fixture", "1")
	cfg.CreateHooks = nil
	reader := &exportHTTPReader{rows: []catalog.Profile{profile}}
	RegisterProfileRecipe(humago.New(mux, cfg), reader)
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code, w.Body.String()
	}
	if code, body := get("/api/profiles/" + id.String() + "/recipe"); code != 200 || strings.Contains(body, "do-not-export") || !strings.Contains(body, `"engine":"native"`) {
		t.Fatalf("success: %d %s", code, body)
	}
	if code, body := get("/api/profiles/not-a-uuid/recipe"); code != 400 || !strings.Contains(body, "invalid profile id") {
		t.Fatalf("bad id: %d %s", code, body)
	}
	if code, body := get("/api/profiles/" + uuid.NewString() + "/recipe"); code != 404 || !strings.Contains(body, "NOT_FOUND") {
		t.Fatalf("missing: %d %s", code, body)
	}
	if code, body := get("/api/profiles/" + id.String() + "/recipe"); code != 200 {
		t.Fatalf("repeat: %d %s", code, body)
	}
	reader.err = context.Canceled
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/profiles/"+id.String()+"/recipe", nil))
	if w.Code != 500 {
		t.Fatalf("reader error: %d %s", w.Code, w.Body.String())
	}
}
