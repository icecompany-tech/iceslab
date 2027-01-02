package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeticket"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const bootstrapRoute = "/api/internal/bootstrap/{token}"

var errBootstrapOrigin = errors.New("bootstrap public origin is unavailable")

func registerNodeRedeem(routes *Shadow, p Parts, pool *pgxpool.Pool, cfg settings.APIStand, clientIP func(*http.Request) string) {
	n := cfg.BootstrapPerMinute
	if n == 0 {
		n = 10
	}
	h := redeemHTTP{clientIP: clientIP, limit: n, gate: gate.NewStore(p.Redis), redeem: func(ctx context.Context, token string) (string, error) {
		return redeemNode(ctx, pool, cfg.PanelOrigin, token)
	}}
	routes.main.Handle("GET "+bootstrapRoute, h)
	routes.patterns[bootstrapRoute] = true
}

type redeemBudget interface {
	CountRouteRequest(context.Context, string, string, int) (gate.LimitVerdict, error)
}
type redeemHTTP struct {
	clientIP func(*http.Request) string
	limit    int
	gate     redeemBudget
	redeem   func(context.Context, string) (string, error)
}

func (h redeemHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := r.PathValue("token")
	if httpjson.UTF16Length(token) > maxReadParamLength {
		writePathLengthError(w, r)
		return
	}
	v, err := h.gate.CountRouteRequest(r.Context(), r.Method+"/api/internal/bootstrap/:token", h.clientIP(r), h.limit)
	if err != nil {
		httpjson.Write(w, 503, map[string]any{"error": "GATE_UNAVAILABLE", "message": "Gate check unavailable, try again"})
		return
	}
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(h.limit))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(v.Remaining))
	w.Header().Set("X-RateLimit-Reset", strconv.Itoa(v.ResetSeconds))
	if !v.Allowed {
		w.Header().Set("Retry-After", strconv.Itoa(v.ResetSeconds))
		httpjson.Write(w, 429, map[string]any{"error": "RATE_LIMITED", "message": "Rate limit exceeded, retry in " + gate.RetryIn(v.TTL), "retryAfterSeconds": v.ResetSeconds})
		return
	}
	const re = "^bs_[A-Za-z0-9_-]+$"
	var c httpjson.Check
	c.Regex("token", token, re, "Invalid string: must match pattern /"+re+"/")
	c.Length("token", token, 0, 64)
	if f := c.Refusal(); f != nil {
		httpjson.Write(w, 400, httpjson.Refused(400, f).Body)
		return
	}
	payload, err := h.redeem(r.Context(), token)
	if err != nil {
		status, code, msg := bootstrapRefusal(err)
		httpjson.Write(w, status, map[string]any{"error": code, "message": msg})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, payload)
	}
}

func bootstrapRefusal(err error) (int, string, string) {
	var f *nodecreate.Refusal
	switch {
	case errors.Is(err, nodeticket.ErrNotFound):
		return 404, "NOT_FOUND", nodeticket.ErrNotFound.Error()
	case errors.Is(err, nodeticket.ErrConsumed):
		return 410, "CONSUMED", nodeticket.ErrConsumed.Error()
	case errors.Is(err, nodeticket.ErrExpired):
		return 410, "EXPIRED", nodeticket.ErrExpired.Error()
	case errors.Is(err, errBootstrapOrigin):
		return 503, "BOOTSTRAP_UNAVAILABLE", "Bootstrap unavailable"
	case errors.As(err, &f) && f.Code == "CORE_VERSION_NOT_LISTED":
		return 409, f.Code, f.Message
	case errors.As(err, &f) && f.Code == "BOOTSTRAP_CONFIG_CHANGED":
		return 409, f.Code, f.Message
	case errors.As(err, &f) && f.Code == "NOT_FOUND":
		return 404, "NOT_FOUND", nodeticket.ErrNotFound.Error()
	default:
		return 500, "INTERNAL_ERROR", "Internal server error"
	}
}

// Read the current installation data before consuming the credential. Fastify
// also spends it before minting a fresh certificate, so an issuance failure
// cannot allow the same ticket to retrieve another private key.
func redeemNode(ctx context.Context, pool *pgxpool.Pool, origin, token string) (string, error) {
	return redeemNodeForID(ctx, pool, origin, token, uuid.Nil)
}

func redeemNodeForID(ctx context.Context, pool *pgxpool.Pool, origin, token string, expected uuid.UUID) (string, error) {
	var in nodematerial.Input
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		validate := func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
			if expected != uuid.Nil && id != expected {
				return nodeticket.ErrNotFound
			}
			if origin == "" {
				return errBootstrapOrigin
			}
			m, err := nodecreate.RedeemMaterial(ctx, tx, id, origin)
			if err != nil {
				return fmt.Errorf("read bootstrap material: %w", err)
			}
			in, err = installInput(m)
			if strings.HasPrefix(token, "bf_") && !nodeticket.VerifyFile(nodeticket.FileSettings{NodeID: m.NodeID, Name: m.Name, Address: m.Address, IntendedEngines: m.IntendedEngines, Hardening: m.Hardening, CoreVersions: m.CoreVersions, CoreRecipes: m.CoreRecipes, HeartbeatSecret: m.HeartbeatSecret}, token) {
				return &nodecreate.Refusal{Code: "BOOTSTRAP_CONFIG_CHANGED", Message: "Node installation settings changed. Request a new download."}
			}
			return err
		}
		var err error
		if strings.HasPrefix(token, "bf_") {
			err = nodeticket.ClaimFile(ctx, tx, expected, token, kernel.SystemClock{}, func(ctx context.Context, tx pgx.Tx) error { return validate(ctx, tx, expected) })
		} else {
			_, err = nodeticket.Claim(ctx, tx, token, kernel.SystemClock{}, validate)
		}
		if err != nil {
			return fmt.Errorf("claim bootstrap ticket: %w", err)
		}
		return nil
	}); err != nil {
		return "", fmt.Errorf("complete bootstrap validation: %w", err)
	}
	var result nodematerial.Result
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = nodematerial.Issue(ctx, tx, in)
		if err != nil {
			return errors.New("failed to issue bootstrap certificate")
		}
		return nil
	}); err != nil {
		return "", errors.New("bootstrap issuance failed")
	}
	return result.Payload, nil
}
