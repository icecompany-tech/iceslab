package app

import (
	"context"
	"fmt"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
	viewcascades "github.com/icecompany-tech/iceslab/apps/panel/internal/views/cascades"
)

func registerTopologyReads(api huma.API, pool *pgxpool.Pool) {
	cascades.Register(api, snapshotCollection[cascades.Cascade]{pool, func(tx pgx.Tx) collection[cascades.Cascade] {
		return cascades.New(cascades.NewDBStore(tx), fleet.NewNodes(tx), routing.RoutePolicies(tx))
	}})
	nodepolicies.Register(api, snapshotCollection[nodepolicies.Policy]{pool, func(tx pgx.Tx) collection[nodepolicies.Policy] {
		return nodepolicies.New(nodepolicies.NewDBStore(tx))
	}})
	viewcascades.Register(api, cascadeStatusReader{pool})
}

type collection[T any] interface {
	List(context.Context) ([]T, error)
	Get(context.Context, uuid.UUID) (T, error)
}

type snapshotCollection[T any] struct {
	pool *pgxpool.Pool
	open func(pgx.Tx) collection[T]
}

func (s snapshotCollection[T]) List(ctx context.Context) ([]T, error) {
	return topologySnapshot(ctx, s.pool, func(tx pgx.Tx) ([]T, error) {
		return s.open(tx).List(ctx)
	})
}

func (s snapshotCollection[T]) Get(ctx context.Context, id uuid.UUID) (T, error) {
	return topologySnapshot(ctx, s.pool, func(tx pgx.Tx) (T, error) {
		return s.open(tx).Get(ctx, id)
	})
}

type cascadeStatusReader struct{ pool *pgxpool.Pool }

func (s cascadeStatusReader) Status(ctx context.Context, id uuid.UUID) (viewcascades.Status, error) {
	return topologySnapshot(ctx, s.pool, func(tx pgx.Tx) (viewcascades.Status, error) {
		v := viewcascades.New(topology.NewReader(tx), fleet.NewNodes(tx), provisioning.NewPushes(tx))
		return v.Status(ctx, id)
	})
}

// A save can replace membership, rules and directions in one commit while a
// node acknowledges a push. All component queries for a response see one version.
func topologySnapshot[T any](ctx context.Context, pool *pgxpool.Pool, read func(pgx.Tx) (T, error)) (T, error) {
	var out T
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = read(tx)
		return err
	})
	if err != nil {
		return out, fmt.Errorf("read topology snapshot: %w", err)
	}
	return out, nil
}
