package app

import (
	"context"
	"net/http"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/jackc/pgx/v5/pgxpool"
)

// featureSubscriptionHandler is a test-only projection-backed /sub handler.
// Each request reads the real atomic snapshot source; no synthetic grants are added here.
func featureSubscriptionHandler(t testing.TB, pool *pgxpool.Pool) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mirror.New(kernel.SystemClock{})
		s, err := snapshotSource(pool)(r.Context())
		if err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := m.Apply("feature-http", s, nil); err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		h := subscriptionHTTP{devices: newDevicePatterns(), origin: "http://127.0.0.1", held: m, queue: &publicRequestLog{}, clock: kernel.SystemClock{}, check: func(context.Context, devicePayload) (contract.HWIDCheck, error) {
			return contract.HWIDCheck{Status: "allowed", Active: 1}, nil
		}}
		h.ServeHTTP(w, r)
	})
}
