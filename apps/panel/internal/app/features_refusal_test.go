package app

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5/pgxpool"
)

// featureRefusalSubscriptionHandler uses the real HWID writer. The public
// snapshot role delegates this check to its authority; this test keeps the same
// transaction and token validation locally, without inventing a denial path.
func featureRefusalSubscriptionHandler(t testing.TB, pool *pgxpool.Pool, systemMax int) http.Handler {
	t.Helper()
	hwid := users.NewHWIDWriter(pool)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mirror.New(kernel.SystemClock{})
		s, err := snapshotSource(pool)(r.Context())
		if err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := m.Apply("feature-refusal", s, nil); err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		h := subscriptionHTTP{devices: newDevicePatterns(), origin: "http://127.0.0.1", held: m, queue: &publicRequestLog{}, clock: kernel.SystemClock{}, check: func(ctx context.Context, p devicePayload) (contract.HWIDCheck, error) {
			if p.UserID == uuid.Nil {
				return contract.HWIDCheck{}, users.ErrHWIDUnauthorized
			}
			return hwid.Authorize(ctx, p.UserID, p.TokenHash, p.HWID, p.Family, systemMax)
		}}
		h.ServeHTTP(w, r)
	})
}
