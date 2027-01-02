package recipes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReplaceHiddenRecipesMasksStorageFailure(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://iceslab@127.0.0.1:1/recipes_test?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close() // Fail the transaction deterministically without a network connection.

	mux := http.NewServeMux()
	humaCfg := huma.DefaultConfig("recipes fixture", "1")
	humaCfg.CreateHooks = nil
	RegisterWrites(humago.New(mux, humaCfg), &Store{db: pool})
	req := httptest.NewRequest(http.MethodPut, "/api/recipes/hidden", strings.NewReader(`{"ids":["fixture"]}`))
	req.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	body := resp.Body.Bytes()
	if resp.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d body=%s", resp.Code, body)
	}
	text := string(body)
	if !strings.Contains(text, "Internal server error") {
		t.Fatalf("generic error missing: %s", text)
	}
	for _, secret := range []string{"hidden recipes:", "closed pool", "connection refused", "dial tcp", "127.0.0.1:1"} {
		if strings.Contains(text, secret) {
			t.Fatalf("storage detail leaked (%q): %s", secret, text)
		}
	}
}
