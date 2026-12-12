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
)

type nodePortCheckWriter struct{ pool *pgxpool.Pool }

func registerNodePortCheck(api huma.API, w nodePortCheckWriter) {
	type input struct {
		ID   string `path:"id"`
		Body struct {
			Port            int    `json:"port"`
			Transport       string `json:"transport"`
			ExceptBindingID string `json:"exceptBindingId,omitempty"`
		}
	}
	huma.Register(api, huma.Operation{OperationID: "checkNodePort", Method: http.MethodPost, Path: "/api/nodes/{id}/port-check", Tags: []string{"nodes"}}, func(ctx context.Context, in *input) (*struct{ Body map[string]any }, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		if in.Body.Port < 1 || in.Body.Port > 65535 || (in.Body.Transport != "tcp" && in.Body.Transport != "udp") {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "port and transport are invalid"))
		}
		var except *uuid.UUID
		if in.Body.ExceptBindingID != "" {
			x, e := uuid.Parse(in.Body.ExceptBindingID)
			if e != nil {
				return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid exceptBindingId"))
			}
			except = &x
		}
		var result map[string]any
		err = pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var found bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&found); e != nil {
				return e
			}
			if !found {
				return pgx.ErrNoRows
			}
			rows, e := tx.Query(ctx, `SELECT b.id,b.port,b.transport,p.name FROM profile_node_bindings b JOIN profiles p ON p.id=b.profile_id WHERE b.node_id=$1 AND b.port=$2 AND ($3::uuid IS NULL OR b.id<>$3) ORDER BY b.id`, id, in.Body.Port, except)
			if e != nil {
				return e
			}
			defer rows.Close()
			conflicts := []any{}
			other := map[string]any(nil)
			for rows.Next() {
				var bid uuid.UUID
				var port int
				var tr, name string
				if e = rows.Scan(&bid, &port, &tr, &name); e != nil {
					return e
				}
				holder := map[string]any{"bindingId": bid.String(), "profileName": name, "port": port, "transport": tr}
				if tr == in.Body.Transport {
					conflicts = append(conflicts, holder)
				} else if other == nil {
					other = holder
				}
			}
			if e = rows.Err(); e != nil {
				return e
			}
			owners, e := contract.ReservedPortOwners(ctx, tx, id, in.Body.Port, in.Body.Transport)
			if e != nil {
				return e
			}
			for _, owner := range owners {
				conflicts = append(conflicts, map[string]any{"owner": owner, "port": in.Body.Port, "transport": in.Body.Transport, "kind": "core"})
			}
			result = map[string]any{"ok": len(conflicts) == 0, "certainty": "full", "conflicts": conflicts, "otherTransport": other, "note": nil}
			return nil
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("check node port: %w", err)
		}
		return &struct{ Body map[string]any }{Body: result}, nil
	})
}
