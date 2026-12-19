package app

import (
	"context"
	"fmt"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The two groups use the same authorization policy. The upload group leaves its body to the bounded multipart reader.
func registerGeoWrites(operations, uploads huma.API, pool *pgxpool.Pool, writers *operatorWriters) {
	r := geoSnapshotReader{pool: pool, sets: routing.NewGeoSets(pool)}
	h := geosets.WriteHooks{Project: func(ctx context.Context, tx pgx.Tx, id uuid.UUID) (any, error) { return r.open(tx).Get(ctx, id) }, MovePin: provisioning.MoveGeoPin,
		Sync: func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
			return writers.nodes.EnqueueInboundSync(ctx, tx, id)
		}, Fetch: func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
			return geosets.EnqueueFetch(ctx, pool, tx, id)
		},
		References: func(ctx context.Context, tx pgx.Tx, name string) ([]geosets.Reference, error) {
			refs, e := r.open(tx).References(ctx, name)
			if e != nil {
				return nil, fmt.Errorf("read geo references: %w", e)
			}
			out := make([]geosets.Reference, 0, len(refs))
			for _, u := range refs {
				out = append(out, geosets.Reference(u))
			}
			return out, nil
		},
		Plan: func(ctx context.Context, tx pgx.Tx, id uuid.UUID) (geosets.RolloutFacts, error) {
			p, e := r.open(tx).Plan(ctx, id)
			if e != nil {
				return geosets.RolloutFacts{}, fmt.Errorf("plan geo rollout: %w", e)
			}
			f := geosets.RolloutFacts{Breaks: p.Breaks}
			for _, b := range p.Breaks {
				f.BrokenEntries = append(f.BrokenEntries, b.Entry)
			}
			for _, n := range p.Nodes {
				f.Nodes = append(f.Nodes, geosets.FilePlan{ID: n.ID, Missing: len(n.FilesToSend) > 0})
			}
			return f, nil
		},
	}
	geosets.RegisterWrites(operations, uploads, geosets.NewWriter(pool, h))
}
