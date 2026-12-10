package app

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type readiness struct {
	database, redis func(context.Context) bool
}
type dependencyState struct {
	Status   string `json:"status"`
	Database string `json:"db"`
	Redis    string `json:"redis"`
}

func (p readiness) check(ctx context.Context) (dependencyState, int) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var databaseOK, redisOK bool
	var probes sync.WaitGroup
	probes.Go(func() { databaseOK = p.database(ctx) })
	probes.Go(func() { redisOK = p.redis(ctx) })
	probes.Wait()
	state := dependencyState{Status: "ok", Database: "ok", Redis: "ok"}
	if !databaseOK {
		state.Database = "down"
	}
	if !redisOK {
		state.Redis = "down"
	}
	if !databaseOK || !redisOK {
		state.Status = "degraded"
		return state, http.StatusServiceUnavailable
	}
	return state, http.StatusOK
}

type healthOutput struct {
	Status int
	Body   dependencyState
}

func (p readiness) register(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "getHealth", Method: http.MethodGet, Path: "/health", Summary: "Check the panel database and cache"}, func(ctx context.Context, _ *struct{}) (*healthOutput, error) {
		state, status := p.check(ctx)
		return &healthOutput{Status: status, Body: state}, nil
	})
}

// A failed Redis-backed gate still reports the dependency state to a public probe.
// All other routes retain the ordinary gate refusal.
func (p readiness) onGateUnavailable(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/health" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	state, _ := p.check(r.Context())
	state.Status = "degraded"
	httpjson.Write(w, http.StatusServiceUnavailable, state)
	return true
}
