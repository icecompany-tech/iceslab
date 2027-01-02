package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/heartbeat"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const heartbeatRoute = "/api/internal/nodes/me/status"

func registerHeartbeat(routes *Shadow, p Parts, pool *pgxpool.Pool, writers *operatorWriters, limit int, clientIP gate.ClientOf) {
	if limit == 0 {
		limit = 120
	}
	budget := gate.NewStore(p.Redis)
	handler := heartbeatHTTP{reader: heartbeat.New(pool), observe: func(ctx context.Context, id uuid.UUID, start string) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		err := trackHeartbeatRestart(ctx, p.Redis, id, start, func(ctx context.Context) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return writers.nodes.EnqueueInboundSync(ctx, tx, id) })
		})
		if err != nil && !errors.Is(err, errHeartbeatStartInput) && p.Logger != nil {
			p.Logger.Warn("heartbeat restart tracking unavailable")
		}
	}}
	routes.main.HandleFunc("GET "+heartbeatRoute, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		v, err := budget.CountRouteRequest(r.Context(), "GET"+heartbeatRoute, clientIP(r), limit)
		if err != nil {
			httpjson.Write(w, 503, map[string]string{"error": "GATE_UNAVAILABLE", "message": "Gate check unavailable, try again"})
			return
		}
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(v.Remaining))
		w.Header().Set("X-RateLimit-Reset", strconv.Itoa(v.ResetSeconds))
		if !v.Allowed {
			w.Header().Set("Retry-After", strconv.Itoa(v.ResetSeconds))
			httpjson.Write(w, 429, map[string]any{"error": "RATE_LIMITED", "message": "Rate limit exceeded, retry in " + gate.RetryIn(v.TTL), "retryAfterSeconds": v.ResetSeconds})
			return
		}
		handler.ServeHTTP(w, r)
	})
	routes.patterns[heartbeatRoute] = true
}
