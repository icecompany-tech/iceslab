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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func registerDeleteNode(api huma.API, pool *pgxpool.Pool, notifications *webhooks.Queue) {
	type input struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "deleteNode", Method: http.MethodDelete, Path: "/api/nodes/{id}", DefaultStatus: http.StatusNoContent, Tags: []string{"nodes"}}, func(ctx context.Context, in *input) (*struct{}, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var locked uuid.UUID
			if e := tx.QueryRow(ctx, `SELECT id FROM nodes WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&locked); errors.Is(e, pgx.ErrNoRows) {
				return pgx.ErrNoRows
			} else if e != nil {
				return fmt.Errorf("lock node for deletion: %w", e)
			}
			var cascade bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cascade_hops WHERE node_id=$1 UNION ALL SELECT 1 FROM cascade_position_nodes WHERE node_id=$1 UNION ALL SELECT 1 FROM cascade_direction_nodes WHERE node_id=$1)`, id).Scan(&cascade); e != nil {
				return fmt.Errorf("check cascade membership: %w", e)
			}
			if cascade {
				return kernel.Refuse("NODE_IN_USE", "node is referenced by a cascade")
			}
			if _, e := tx.Exec(ctx, `DELETE FROM profile_node_bindings WHERE node_id=$1`, id); e != nil {
				return fmt.Errorf("remove node bindings: %w", e)
			}
			result, e := tx.Exec(ctx, `UPDATE nodes SET deleted_at=now(), chain_secret=NULL, hysteria_tls=NULL, warp_account=NULL, public_key=NULL, updated_at=now() WHERE id=$1 AND deleted_at IS NULL`, id)
			if e != nil {
				return fmt.Errorf("mark node deleted: %w", e)
			}
			if result.RowsAffected() != 1 {
				return pgx.ErrNoRows
			}
			if notifications == nil {
				return errors.New("node deletion notifications are not configured")
			}
			return notifications.EnqueueNodeDeleted(ctx, tx, id)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("delete node transaction: %w", err)
		}
		return &struct{}{}, nil
	})
}
