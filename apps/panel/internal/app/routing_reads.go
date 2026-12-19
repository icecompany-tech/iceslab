package app

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	view "github.com/icecompany-tech/iceslab/apps/panel/internal/views/geosets"
)

type geoSnapshotReader struct {
	pool *pgxpool.Pool
	sets *routing.GeoSets
}

func (r geoSnapshotReader) open(tx pgx.Tx) *view.View {
	return view.New(r.sets.WithDB(tx), routing.RoutePolicies(tx), topology.NewReader(tx), fleet.NewNodes(tx), provisioning.NewPins(tx))
}

func (r geoSnapshotReader) List(ctx context.Context) ([]view.Set, error) {
	return topologySnapshot(ctx, r.pool, func(tx pgx.Tx) ([]view.Set, error) { return r.open(tx).List(ctx) })
}

func (r geoSnapshotReader) Get(ctx context.Context, id uuid.UUID) (view.Set, error) {
	return topologySnapshot(ctx, r.pool, func(tx pgx.Tx) (view.Set, error) { return r.open(tx).Get(ctx, id) })
}

func (r geoSnapshotReader) Plan(ctx context.Context, id uuid.UUID) (view.Plan, error) {
	return topologySnapshot(ctx, r.pool, func(tx pgx.Tx) (view.Plan, error) { return r.open(tx).Plan(ctx, id) })
}
