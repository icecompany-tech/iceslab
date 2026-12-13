package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
)

type nodeWarpWriter struct {
	pool  *pgxpool.Pool
	queue interface {
		EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
	}
}

func registerDisableNodeWarp(api huma.API, w nodeWarpWriter, fleetNodes *contract.Nodes) {
	type input struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "disableNodeWarp", Method: http.MethodDelete, Path: "/api/nodes/{id}/warp", Tags: []string{"nodes"}}, func(ctx context.Context, in *input) (*struct{ Body nodes.PublicNode }, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		err = pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var found bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&found); e != nil {
				return fmt.Errorf("check WARP node: %w", e)
			}
			if !found {
				return pgx.ErrNoRows
			}
			if _, e := tx.Exec(ctx, `UPDATE nodes SET warp_enabled=false, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id); e != nil {
				return fmt.Errorf("disable WARP: %w", e)
			}
			if w.queue != nil {
				return w.queue.EnqueueInboundSync(ctx, tx, id)
			}
			return nil
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("disable WARP transaction: %w", err)
		}
		row, ok, err := fleetNodes.Live(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read node after disabling WARP: %w", err)
		}
		if !ok {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		return &struct{ Body nodes.PublicNode }{Body: nodes.CreatedNode(row)}, nil
	})
}
