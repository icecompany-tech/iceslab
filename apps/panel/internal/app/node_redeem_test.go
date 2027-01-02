package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeticket"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
)

func TestBootstrapHTTPBudgetAndErrors(t *testing.T) {
	cache := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: cache.Addr(), MaxRetries: -1})
	defer func() { _ = rdb.Close() }()
	calls := 0
	peer := "127.0.0.1"
	h := redeemHTTP{gate: gate.NewStore(rdb), clientIP: func(*http.Request) string { return peer }, limit: 3, redeem: func(_ context.Context, token string) (string, error) {
		calls++
		switch token {
		case "bs_ok":
			return "fixture-payload", nil
		case "bs_consumed":
			return "", nodeticket.ErrConsumed
		case "bs_expired":
			return "", nodeticket.ErrExpired
		case "bs_gone":
			return "", nodeticket.ErrNotFound
		case "bs_catalog":
			return "", &nodecreate.Refusal{Code: "CORE_VERSION_NOT_LISTED", Message: "Core versions refused"}
		default:
			return "", errors.New("synthetic private diagnostic")
		}
	}}
	mux := http.NewServeMux()
	mux.Handle("GET "+bootstrapRoute, h)
	get := func(token string, status int, want string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/internal/bootstrap/"+token, nil))
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("bootstrap returned %d", w.Code)
		}
		if status == http.StatusOK {
			if w.Body.String() != want || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
				t.Fatal("invalid payload response")
			}
		} else {
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error != want || strings.Contains(w.Body.String(), "synthetic private") {
				t.Fatal("unexpected bootstrap error body")
			}
		}
		return w
	}
	get("bf_private", 400, "VALIDATION_ERROR")
	get("bs_ok", 200, "fixture-payload")
	get("bs_consumed", 410, "CONSUMED")
	w := get("bad", 429, "RATE_LIMITED")
	if calls != 2 || w.Header().Get("Retry-After") != "60" || w.Header().Get("X-RateLimit-Remaining") != "0" || w.Header().Get("X-RateLimit-Limit") != "3" || cache.Exists("fastify-rate-limit-"+peer) {
		t.Fatal("invalid route-specific budget")
	}
	keys := cache.Keys()
	if len(keys) != 1 || keys[0] != "fastify-rate-limit-GET/api/internal/bootstrap/:token-"+peer {
		t.Fatal("unexpected bootstrap rate key")
	}
	cache.FastForward(time.Minute)
	get("bs_gone", 404, "NOT_FOUND")
	get("bs_expired", 410, "EXPIRED")
	get("bs_catalog", 409, "CORE_VERSION_NOT_LISTED")
	peer = "127.0.0.2"
	get("bs_error", 500, "INTERNAL_ERROR")
}
