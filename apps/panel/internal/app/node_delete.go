package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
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
			name, err := fleet.NodeName(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("lock node for deletion: %w", err)
			}
			names, err := topology.NewReader(tx).CascadesUsingNode(ctx, id)
			if err != nil {
				return fmt.Errorf("check cascade membership: %w", err)
			}
			if len(names) > 0 {
				return nodeCascadeConflict(name, names)
			}
			if err := catalog.DeleteNodeBindings(ctx, tx, id); err != nil {
				return fmt.Errorf("remove node bindings: %w", err)
			}
			if err := fleet.RetireLiveNode(ctx, tx, id); err != nil {
				return fmt.Errorf("mark node deleted: %w", err)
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
			var denied *kernel.Refusal
			if errors.As(err, &denied) {
				return nil, httpjson.Refused(http.StatusConflict, denied)
			}
			return nil, fmt.Errorf("delete node transaction: %w", err)
		}
		return &struct{}{}, nil
	})
}

// Keep the operator response compatible with NodeInUseByCascadeError.
func nodeCascadeConflict(name string, names []string) *httpjson.Answer {
	noun, chains, object, subject := "cascade", "that chain", "it", "it is"
	if len(names) > 1 {
		noun, chains, object, subject = "cascades", "those chains", "them", "they are"
	}
	message := fmt.Sprintf(`Node "%s" is part of the %s "%s". Deleting it would leave %s pointing at a node that is gone, and the panel would stop pushing config to every node in %s, now or the day %s switched on. Move this node out of the cascade, or delete the cascade, and then delete this one.`, name, noun, strings.Join(names, `", "`), chains, object, subject)
	refusal := kernel.Refuse("NODE_IN_USE_BY_CASCADE", message)
	refusal.Fields = map[string]any{"cascades": names}
	return httpjson.Refused(http.StatusConflict, refusal)
}
