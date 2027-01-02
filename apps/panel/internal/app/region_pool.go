package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

const regionalPath = "/api/cascades/{id}/regional-pool"

var regionDigestPattern = regexp.MustCompile("^[0-9a-f]{64}$")

type regionalPreview struct {
	Status    string      `json:"status"`
	Tag       int         `json:"tag"`
	Before    []uuid.UUID `json:"before"`
	After     []uuid.UUID `json:"after"`
	SyncNodes []uuid.UUID `json:"syncNodes"`
	Digest    string      `json:"digest"`
}

func parseRegionalChange(in *productAccessInput) (c cascades.RegionPoolChange, digest string, valid bool) {
	f, ok := strictOperatorFields(in.RawBody, 6)
	var mode, action string
	if !ok || json.Unmarshal(f["mode"], &mode) != nil || json.Unmarshal(f["action"], &action) != nil ||
		(action != "add" && action != "remove") {
		return
	}
	c.Remove = action == "remove"
	if c.CascadeID, ok = sharedAuthorityUUID(in.ID); !ok {
		return
	}
	for key, dst := range map[string]*uuid.UUID{"nodeId": &c.NodeID, "directionId": &c.DirectionID, "regionId": &c.RegionID} {
		var raw string
		if json.Unmarshal(f[key], &raw) != nil {
			return
		}
		if *dst, ok = sharedAuthorityUUID(raw); !ok {
			return
		}
	}
	if mode == "preview" && len(f) == 5 {
		return c, "", true
	}
	valid = mode == "apply" && len(f) == 6 && json.Unmarshal(f["expectedDigest"], &digest) == nil && regionDigestPattern.MatchString(digest)
	return
}

func regionalFailure(err error) *httpjson.Answer {
	var conflict *pgconn.PgError
	if errors.Is(err, cascades.ErrNoRow) {
		return createAnswer(404, "NOT_FOUND", "Cascade not found")
	}
	if errors.Is(err, cascades.ErrRegionNoReserve) || errors.Is(err, cascades.ErrRegionIneligible) || errors.Is(err, cascades.ErrRegionChanged) ||
		errors.Is(err, exitrights.ErrUnconfirmed) || errors.Is(err, exitrights.ErrLeaseConflict) || errors.Is(err, cascades.ErrInvalidWrite) ||
		errors.As(err, new(*cascades.NodeInOtherCascadeError)) || errors.As(err, new(*cascades.CapabilityError)) ||
		errors.As(err, new(*cascades.EntryPolicyNotFoundError)) || errors.As(err, new(*cascades.LinkPortInUseError)) ||
		(errors.As(err, &conflict) && (conflict.Code == "40001" || conflict.Code == "40P01" || conflict.Code == "23505" && conflict.ConstraintName == "regional_exit_conflict")) {
		return createAnswer(409, "REGIONAL_POOL_CHANGED", "Refresh the cascade and preview again")
	}
	return createAnswer(500, "INTERNAL_ERROR", "Unable to change regional pool")
}

func registerRegionalPool(api huma.API, p Parts, pool *pgxpool.Pool, effects cascades.WriteEffects, origin string, clock kernel.Clock) {
	admin := operatorChangeGroup(api, p, origin)
	deps := cascadeDependencies(effects)
	deps.RecordRegion = func(ctx context.Context, tx pgx.Tx, row cascades.Row, plan cascades.RegionPoolPlan) error {
		actor, err := operatorAuditActor(ctx)
		if err != nil {
			return err
		}
		detail, err := json.Marshal(map[string]int{"directions": 1, "nodes": len(plan.SyncNodes)})
		if err != nil {
			return fmt.Errorf("marshal regional pool audit detail: %w", err)
		}
		return journal.NewWriter(tx, p.Redis, clock, p.Logger).Record(ctx, journal.Entry{
			Action: "cascade.update", Outcome: "ok", Actor: actor, Target: journal.Party{Kind: "cascade", ID: &row.ID, Label: row.Name}, Detail: detail,
		})
	}
	writer := cascades.NewWriter(pool, deps)
	group := huma.NewGroup(admin)
	group.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		req, w := humago.Unwrap(ctx)
		if req.URL.RawQuery != "" || req.URL.ForceQuery {
			httpjson.Write(w, 400, map[string]string{"error": "INVALID_REGIONAL_POOL"})
			return
		}
		next(ctx)
	})
	type reply struct{ Body any }
	huma.Register(group, regionalOperation(), func(ctx context.Context, in *productAccessInput) (*reply, error) {
		c, digest, ok := parseRegionalChange(in)
		if !ok {
			return nil, createAnswer(400, "INVALID_REGIONAL_POOL", "Invalid regional pool request")
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if digest == "" {
			plan, err := writer.PreviewRegionPool(ctx, c)
			if err != nil {
				return nil, regionalFailure(err)
			}
			return &reply{Body: regionalPreview{Status: "preview", Tag: plan.Tag, Before: plan.Before, After: plan.After, SyncNodes: plan.SyncNodes, Digest: plan.Digest}}, nil
		}
		if err := writer.ApplyRegionPool(ctx, c, digest); err != nil {
			return nil, regionalFailure(err)
		}
		if p.refreshSubscriptions != nil {
			p.refreshSubscriptions()
		}
		return &reply{Body: map[string]string{"status": "queued"}}, nil
	})
	path := api.OpenAPI().Paths[regionalPath]
	path.Post = documentNodeWrite(path.Post, regionalBody())
	path.Post.Responses["200"] = regionalResponse()
}
