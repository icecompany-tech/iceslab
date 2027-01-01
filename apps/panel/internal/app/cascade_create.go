package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

func newCascadeWriter(pool *pgxpool.Pool, effects cascades.WriteEffects) *cascades.Writer {
	return cascades.NewWriter(pool, cascadeDependencies(effects))
}

func cascadeDependencies(effects cascades.WriteEffects) cascades.WriterDependencies {
	return cascades.WriterDependencies{Effects: effects,
		ManagedDirections: exitrights.ManagedRegionalDirections,
		ClaimRegion:       exitrights.ClaimRegionalExit,
		RegionalExit: func(ctx context.Context, tx pgx.Tx, id, region, direction uuid.UUID, removed bool) (cascades.RegionEvidence, bool, error) {
			proof, ok, err := exitrights.CheckRegionalExit(ctx, tx, id, region, direction, removed)
			return cascades.RegionEvidence(proof), ok, err
		}}
}

func registerCascadeWrites(api huma.API, p Parts, pool *pgxpool.Pool, effects cascades.WriteEffects) {
	writer := newCascadeWriter(pool, effects)
	reader := cascades.New(cascades.NewDBStore(pool), fleet.NewNodes(pool), routing.RoutePolicies(pool))
	cascades.RegisterCreate(api, writer, recordCascadeCreate(p, pool))
	cascades.RegisterUpdate(api, writer, reader)
	cascades.RegisterDelete(api, cascades.NewDeleteWriter(pool, effects))
	cascades.RegisterTunnelRotate(api, cascades.NewTunnelRotateWriter(pool, effects), reader)
}

func recordCascadeCreate(p Parts, pool *pgxpool.Pool) func(context.Context, string, *cascades.Cascade, error) {
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	events := journal.NewWriter(pool, p.Redis, kernel.SystemClock{}, logger)
	return func(ctx context.Context, name string, created *cascades.Cascade, result error) {
		actor, err := operatorAuditActor(ctx)
		entry := journal.Entry{Actor: actor, Target: journal.Party{Kind: "cascade", Label: name}, Action: "cascade.create", Outcome: "failed"}
		var refusal *httpjson.Answer
		switch {
		case created != nil:
			entry.Outcome, entry.Target.ID = "ok", &created.ID
			nodes := map[uuid.UUID]struct{}{}
			for _, h := range created.Hops {
				nodes[h.NodeID] = struct{}{}
			}
			for _, pos := range created.Positions {
				for _, id := range pos.NodeIDs {
					nodes[id] = struct{}{}
				}
			}
			for _, dir := range created.Directions {
				for _, id := range dir.NodeIDs {
					nodes[id] = struct{}{}
				}
			}
			if err == nil {
				entry.Detail, err = json.Marshal(map[string]int{"directions": len(created.Directions), "nodes": len(nodes)})
			}
		case errors.As(result, &refusal) && refusal.Status < 500:
			entry.Outcome = "refused"
			entry.Refusal, _ = refusal.Body["error"].(string)
		}
		if err == nil {
			err = events.Record(ctx, entry)
		}
		if err != nil {
			logger.ErrorContext(ctx, "could not record cascade creation audit", "error", err)
		}
	}
}
