package app

import (
	"context"
	"encoding/json"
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
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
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
			var cores []byte
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM nodes WHERE id=$1 AND deleted_at IS NULL), COALESCE((SELECT cores FROM nodes WHERE id=$1 AND deleted_at IS NULL),'null'::jsonb)`, id).Scan(&found, &cores); e != nil {
				return e
			}
			if !found {
				return pgx.ErrNoRows
			}
			rows, e := tx.Query(ctx, `SELECT b.port,b.transport,p.name FROM profile_node_bindings b JOIN profiles p ON p.id=b.profile_id WHERE b.node_id=$1 AND b.port=$2 AND ($3::uuid IS NULL OR b.id<>$3) ORDER BY b.id`, id, in.Body.Port, except)
			if e != nil {
				return e
			}
			defer rows.Close()
			conflicts := []any{}
			other := map[string]any(nil)
			appendHolder := func(holder map[string]any, transport string) {
				if transport == in.Body.Transport {
					conflicts = append(conflicts, holder)
				} else if other == nil {
					other = holder
				}
			}
			for rows.Next() {
				var port int
				var tr, name string
				if e = rows.Scan(&port, &tr, &name); e != nil {
					return e
				}
				holder := map[string]any{"kind": "profile", "name": name, "port": port, "transport": tr}
				appendHolder(holder, tr)
			}
			if e = rows.Err(); e != nil {
				return e
			}
			type claim struct {
				holder    map[string]any
				transport string
			}
			cascadeClaims := make([]claim, 0)
			coreClaims := make([]claim, 0)
			for _, transport := range []string{"tcp", "udp"} {
				owners, e := contract.ReservedPortOwners(ctx, tx, id, in.Body.Port, transport)
				if e != nil {
					return e
				}
				for _, owner := range owners {
					coreClaims = append(coreClaims, claim{holder: map[string]any{"ownerKey": owner, "port": in.Body.Port, "transport": transport, "kind": "core-service"}, transport: transport})
				}
				cascadeNames, e := topology.NewReader(tx).ReceivingPortCascades(ctx, id, int32(in.Body.Port), transport)
				if e != nil {
					return e
				}
				for _, name := range cascadeNames {
					cascadeClaims = append(cascadeClaims, claim{holder: map[string]any{"name": name, "port": in.Body.Port, "transport": transport, "kind": "cascade"}, transport: transport})
				}
			}
			for _, c := range cascadeClaims {
				appendHolder(c.holder, c.transport)
			}
			for _, c := range coreClaims {
				appendHolder(c.holder, c.transport)
			}
			note := any(nil)
			// A node without a complete reserved-port inventory cannot promise
			// that an apparently free socket is actually free.
			// Keep the conflict result useful, but expose the same warning as
			// Fastify for callers that need to decide whether to proceed.
			certainty := "partial"
			if reservedPortsComplete(cores) {
				certainty = "full"
			}
			if certainty != "full" {
				note = "reserved-ports-unknown"
			}
			result = map[string]any{"ok": len(conflicts) == 0, "certainty": certainty, "conflicts": conflicts, "otherTransport": otherTransportValue(other), "note": note}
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

func otherTransportValue(holder map[string]any) any {
	if holder == nil {
		return nil
	}
	return map[string]any{"holder": holder}
}

func reservedPortsComplete(raw []byte) bool {
	var inventory struct {
		Cores []map[string]json.RawMessage `json:"cores"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &inventory) != nil || len(inventory.Cores) == 0 {
		return false
	}
	for _, core := range inventory.Cores {
		reserved, ok := core["reservedPorts"]
		if !ok || len(reserved) == 0 || string(reserved) == "null" {
			return false
		}
		var ports []json.RawMessage
		if json.Unmarshal(reserved, &ports) != nil {
			return false
		}
	}
	return true
}
