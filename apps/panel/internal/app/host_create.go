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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostinput"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type hostDependencies struct{ writers *operatorWriters }

func (hostDependencies) NodeName(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, bool, error) {
	n, e := fleet.NodeName(ctx, tx, id)
	if errors.Is(e, pgx.ErrNoRows) {
		return "", false, nil
	}
	if e != nil {
		return "", false, fmt.Errorf("read live host node: %w", e)
	}
	return n, true, nil
}
func (hostDependencies) CheckCore(ctx context.Context, tx pgx.Tx, id uuid.UUID, p hostcreate.CoreProfile) error {
	if e := fleet.CheckCore(ctx, tx, id, p.Protocol, p.Engine, p.AWGProtocol); e != nil {
		return fmt.Errorf("check binding core: %w", e)
	}
	return nil
}
func (d hostDependencies) CheckExistingBinding(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string, p hostcreate.CoreProfile) error {
	if err := d.CheckCore(ctx, tx, id, p); err != nil {
		return err
	}
	if err := fleet.CheckRenderableCore(ctx, tx, id, p.Protocol, p.Engine); err != nil {
		return fmt.Errorf("check node render engine for %s: %w", name, err)
	}
	return nil
}
func (d hostDependencies) CheckNewBinding(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string, p hostcreate.CoreProfile, port int32, transport string) error {
	if e := d.CheckHostMovePort(ctx, tx, id, name, port, transport); e != nil {
		return e
	}
	if e := d.CheckCore(ctx, tx, id, p); e != nil {
		return e
	}
	if e := fleet.CheckRenderableCore(ctx, tx, id, p.Protocol, p.Engine); e != nil {
		return fmt.Errorf("check node render engine: %w", e)
	}
	if p.Protocol == "amneziawg" && p.AWGProtocol != nil && *p.AWGProtocol == 3 {
		return ensureAWG3Geometry(ctx, tx, id)
	}
	if p.Protocol == "hysteria" && (p.Engine == nil || *p.Engine == "" || *p.Engine == "hysteria" || *p.Engine == "singbox") {
		return ensureHysteriaTLS(ctx, tx, id)
	}
	return nil
}

// CheckNewBindingPreview performs the read-only portion of the new-binding
// gate. Geometry/TLS ensure helpers intentionally stay on the apply path:
// preview must not mutate node metadata while it plans ports.
func (d hostDependencies) CheckNewBindingPreview(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string, p hostcreate.CoreProfile, port int32, transport string) error {
	if err := d.CheckHostMovePort(ctx, tx, id, name, port, transport); err != nil {
		return err
	}
	if err := d.CheckCore(ctx, tx, id, p); err != nil {
		return err
	}
	if err := fleet.CheckRenderableCore(ctx, tx, id, p.Protocol, p.Engine); err != nil {
		return fmt.Errorf("check node render engine: %w", err)
	}
	return nil
}
func (hostDependencies) HiddenByNode(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*hostcreate.Hiding, error) {
	m, e := topology.NewReader(tx).HiddenNodes(ctx)
	if e != nil {
		return nil, fmt.Errorf("read host visibility: %w", e)
	}
	if h, ok := m[id]; ok {
		return &hostcreate.Hiding{CascadeID: h.CascadeID, CascadeName: h.CascadeName}, nil
	}
	return nil, nil
}
func (d hostDependencies) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if e := d.writers.nodes.EnqueueInboundSync(ctx, tx, id); e != nil {
		return fmt.Errorf("enqueue host inbound sync: %w", e)
	}
	return nil
}

func (d hostDependencies) EnqueueBindingDeleted(ctx context.Context, tx pgx.Tx, _ uuid.UUID, _ uuid.UUID, nodeID uuid.UUID) error {
	return d.EnqueueInboundSync(ctx, tx, nodeID)
}

type hostCreator interface {
	Create(context.Context, hostinput.Create) (hostcreate.Host, error)
}
type bulkHostCreator interface {
	BulkPreview(context.Context, []hostcreate.BulkInput, hostcreate.BulkRange) (hostcreate.BulkPlan, error)
	BulkCreate(context.Context, []hostcreate.BulkInput, hostcreate.BulkRange, string) ([]hostcreate.BulkResult, error)
}
type hostCreateReply struct{ Body hostcreate.Host }

func registerCreateHost(api huma.API, w hostCreator) {
	op := huma.Operation{OperationID: "createHost", Method: http.MethodPost, Path: "/api/hosts", DefaultStatus: 201, Summary: "Create a host for an existing or new binding", Tags: []string{"hosts"}}
	huma.Register(api, op, func(ctx context.Context, _ *struct{}) (*hostCreateReply, error) {
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok {
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		if len(raw) == 0 {
			var c httpjson.Check
			c.Issue(httpjson.BodyTypeIssue("object", []any{}, httpjson.AbsentBody{}))
			return nil, httpjson.Refused(400, c.Refusal())
		}
		in, e := hostinput.Parse(raw)
		if e != nil {
			var v *hostinput.ValidationError
			if errors.As(e, &v) {
				a := createAnswer(400, "VALIDATION_ERROR", "Invalid input")
				a.Body["issues"] = v.Issues
				return nil, a
			}
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		row, e := w.Create(ctx, in)
		if e != nil {
			var r *hostcreate.Refusal
			var core *fleet.CoreGateError
			switch {
			case errors.As(e, &r):
				return nil, &httpjson.Answer{Status: r.Status, Body: r.Body}
			case errors.As(e, &core):
				return nil, &httpjson.Answer{Status: 409, Body: core.Body}
			default:
				return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
			}
		}
		return &hostCreateReply{Body: row}, nil
	})
	path := api.OpenAPI().Paths["/api/hosts"]
	path.Post = documentNodeWrite(path.Post, hostCreateRequestBody())
	if bulk, ok := w.(bulkHostCreator); ok {
		registerBulkHosts(api, bulk)
	}
}

func registerDeleteHost(api huma.API, w *hostcreate.Writer) {
	type idInput struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "deleteHost", Method: http.MethodDelete, Path: "/api/hosts/{id}", DefaultStatus: http.StatusNoContent, Summary: "Delete a host", Tags: []string{"hosts"}}, func(ctx context.Context, in *idInput) (*struct{}, error) {
		id, r := httpjson.ParseUUID("id", in.ID)
		if r != nil {
			return nil, httpjson.Refused(400, r)
		}
		if err := w.Delete(ctx, id, in.ID); err != nil {
			var refused *hostcreate.Refusal
			if errors.As(err, &refused) {
				return nil, &httpjson.Answer{Status: refused.Status, Body: refused.Body}
			}
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
		return nil, nil
	})
}

func (d hostDependencies) CheckHostMovePort(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string, port int32, transport string) error {
	cascades, e := topology.NewReader(tx).ReceivingPortCascades(ctx, id, port, transport)
	if e != nil {
		return fmt.Errorf("read cascade sockets: %w", e)
	}
	if len(cascades) > 0 {
		return cascadePortRefusal(port, name, transport, cascades[0])
	}
	owners, e := fleet.ReservedPortOwners(ctx, tx, id, int(port), transport)
	if e != nil {
		return fmt.Errorf("read service sockets: %w", e)
	}
	if len(owners) > 0 {
		conflicts := make([]map[string]any, 0, len(owners))
		for _, owner := range owners {
			conflicts = append(conflicts, map[string]any{"kind": "core-service", "ownerKey": owner, "port": port, "transport": transport})
		}
		msg := fmt.Sprintf("Port %d/%s on node \"%s\" is held by a core service (%s). That one cannot be moved: pick a different port for this profile.", port, strings.ToUpper(transport), name, owners[0])
		return &hostcreate.Refusal{Status: 409, Body: map[string]any{"error": "PORT_TAKEN_CORE_SERVICE", "message": msg, "conflicts": conflicts}}
	}
	return nil
}

func cascadePortRefusal(port int32, node, transport, cascade string) *hostcreate.Refusal {
	upper := strings.ToUpper(transport)
	msg := fmt.Sprintf("Port %d/%s on node \"%s\" is the inter-hop link port of cascade \"%s\". Cascade link ports are assigned automatically from 24000 up; pick a port outside that range for this profile.", port, upper, node, cascade)
	return &hostcreate.Refusal{Status: 409, Body: map[string]any{"error": "PORT_TAKEN_CASCADE", "message": msg, "conflicts": []map[string]any{{"kind": "cascade", "name": cascade, "port": port, "transport": transport}}}}
}
