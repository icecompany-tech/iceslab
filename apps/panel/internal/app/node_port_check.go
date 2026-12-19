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

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type nodePortCheckWriter struct{ pool *pgxpool.Pool }

type nodePortCheckBody struct {
	Port            int
	Transport       string
	ExceptBindingID string
}

func parseNodePortCheckBody(raw []byte) (nodePortCheckBody, error) {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nodePortCheckBody{}, errors.New("body must be an object")
	}
	var body struct {
		Port      int    `json:"port"`
		Transport string `json:"transport"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nodePortCheckBody{}, errors.New("port and transport are invalid")
	}
	out := nodePortCheckBody{Port: body.Port, Transport: body.Transport}
	if value, ok := fields["exceptBindingId"]; ok {
		if string(value) == "null" || json.Unmarshal(value, &out.ExceptBindingID) != nil || out.ExceptBindingID == "" {
			return nodePortCheckBody{}, errors.New("invalid exceptBindingId")
		}
		if _, err := uuid.Parse(out.ExceptBindingID); err != nil {
			return nodePortCheckBody{}, errors.New("invalid exceptBindingId")
		}
	}
	return out, nil
}

func registerNodePortCheck(api huma.API, w nodePortCheckWriter) {
	type pathInput struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "checkNodePort", Method: http.MethodPost, Path: "/api/nodes/{id}/port-check", Tags: []string{"nodes"}}, func(ctx context.Context, in *pathInput) (*struct{ Body map[string]any }, error) {
		id, err := uuid.Parse(in.ID)
		if err != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "body is required"))
		}
		body, parseErr := parseNodePortCheckBody(raw)
		if parseErr != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", parseErr.Error()))
		}
		if body.Port < 1 || body.Port > 65535 || (body.Transport != "tcp" && body.Transport != "udp") {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "port and transport are invalid"))
		}
		var except *uuid.UUID
		if body.ExceptBindingID != "" {
			x, e := uuid.Parse(body.ExceptBindingID)
			if e != nil {
				return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid exceptBindingId"))
			}
			except = &x
		}
		var result map[string]any
		err = pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			cores, e := contract.NewNodes(tx).PortInventory(ctx, id)
			if e != nil {
				return fmt.Errorf("check node existence: %w", e)
			}
			rows, e := catalog.NodePortBindings(ctx, tx, id, int32(body.Port), except)
			if e != nil {
				return fmt.Errorf("load bound ports: %w", e)
			}

			conflicts := []any{}
			other := map[string]any(nil)
			appendHolder := func(holder map[string]any, transport string) {
				if transport == body.Transport {
					conflicts = append(conflicts, holder)
				} else if other == nil {
					other = holder
				}
			}
			for _, r := range rows {
				holder := map[string]any{"kind": "profile", "name": r.Name, "port": r.Port, "transport": r.Transport}
				appendHolder(holder, r.Transport)
			}
			type claim struct {
				holder    map[string]any
				transport string
			}
			cascadeClaims := make([]claim, 0)
			coreClaims := make([]claim, 0)
			for _, transport := range []string{"tcp", "udp"} {
				owners, e := contract.ReservedPortOwners(ctx, tx, id, body.Port, transport)
				if e != nil {
					return fmt.Errorf("read reserved port owners: %w", e)
				}
				for _, owner := range owners {
					coreClaims = append(coreClaims, claim{holder: map[string]any{"ownerKey": owner, "port": body.Port, "transport": transport, "kind": "core-service"}, transport: transport})
				}
				cascadeNames, e := topology.NewReader(tx).ReceivingPortCascades(ctx, id, int32(body.Port), transport)
				if e != nil {
					return fmt.Errorf("read cascade port claims: %w", e)
				}
				for _, name := range cascadeNames {
					cascadeClaims = append(cascadeClaims, claim{holder: map[string]any{"name": name, "port": body.Port, "transport": transport, "kind": "cascade"}, transport: transport})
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
	path := api.OpenAPI().Paths["/api/nodes/{id}/port-check"]
	schema := &huma.Schema{Type: "object", Required: []string{"port", "transport"}, Properties: map[string]*huma.Schema{"port": {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)}, "transport": {Type: "string", Enum: []any{"tcp", "udp"}}, "exceptBindingId": {Type: "string", Format: "uuid"}}}
	path.Post = documentNodeWrite(path.Post, &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}})
	path.Post.Responses["200"].Content["application/json"].Schema = portCheckResultSchema()
}

func portCheckResultSchema() *huma.Schema {
	holder := func(kind, label string) *huma.Schema {
		return &huma.Schema{Type: "object", AdditionalProperties: false, Required: []string{"kind", "port", "transport", label}, Properties: map[string]*huma.Schema{
			"kind":      {Type: "string", Enum: []any{kind}},
			"port":      {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)},
			"transport": {Type: "string", Enum: []any{"tcp", "udp"}},
			label:       {Type: "string"},
		}}
	}
	owner := &huma.Schema{OneOf: []*huma.Schema{holder("profile", "name"), holder("cascade", "name"), holder("core-service", "ownerKey")}}
	return &huma.Schema{Type: "object", Required: []string{"ok", "certainty", "conflicts", "otherTransport", "note"}, Properties: map[string]*huma.Schema{
		"ok":             {Type: "boolean"},
		"certainty":      {Type: "string", Enum: []any{"full", "partial"}},
		"conflicts":      {Type: "array", Items: owner},
		"otherTransport": {Type: "object", Nullable: true, Required: []string{"holder"}, Properties: map[string]*huma.Schema{"holder": owner}},
		"note":           {Type: "string", Nullable: true, Enum: []any{"reserved-ports-unknown", nil}},
	}}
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
