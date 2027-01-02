package cascades

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type listBody struct {
	Cascades []Cascade `json:"cascades"`
	// Fields is what this server renders, answered with no cascade too.
	Fields []string `json:"fields"`
}

// RegisterTunnelRotate exposes the explicit credential-rotation action.
func RegisterTunnelRotate(api huma.API, writer *TunnelRotateWriter, reader readService) {
	type item struct {
		ID string `path:"id"`
	}
	op := huma.Operation{OperationID: "rotateCascadeTunnels", Method: http.MethodPost, Path: "/api/cascades/{id}/tunnels/rotate", DefaultStatus: http.StatusOK, Tags: []string{"cascades"}}
	huma.Register(api, op, func(ctx context.Context, in *item) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		raw, _ := httpjson.ParsedJSON(ctx)
		pair, parseErr := parseRotatePair(raw)
		if parseErr != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", parseErr.Error()))
		}
		if err := writer.Rotate(ctx, id, pair); err != nil {
			var missing *TunnelNotFoundError
			if errors.As(err, &missing) {
				return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("TUNNEL_NOT_FOUND", missing.Error()))
			}
			if errors.Is(err, ErrNoRow) {
				return nil, httpjson.MissingID("Cascade", in.ID)
			}
			return nil, fmt.Errorf("rotate cascade tunnels: %w", err)
		}
		c, err := reader.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read rotated cascade: %w", err)
		}
		return &oneOutput{Body: c}, nil
	})
	// Huma must leave the already parsed request stream alone.
	path := api.OpenAPI().Paths[op.Path]
	documented := *path.Post
	pair := func(id *huma.Schema, required ...string) *huma.Schema {
		return &huma.Schema{Type: "object", AdditionalProperties: false, Required: required, Properties: map[string]*huma.Schema{"fromNodeId": id, "toNodeId": id}}
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{
		{Type: "null"},
		{Type: "object", MaxProperties: new(0), AdditionalProperties: false},
		pair(&huma.Schema{Type: "string", Format: "uuid", MinLength: new(1)}, "fromNodeId", "toNodeId"),
	}}
	documented.RequestBody = &huma.RequestBody{Description: "Omit the body or send null or an empty object to rotate all tunnels. Supply both node IDs to rotate one pair.", Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
	path.Post = &documented

}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Cascade
}

type readService interface {
	List(context.Context) ([]Cascade, error)
	Get(context.Context, uuid.UUID) (Cascade, error)
}

type deleteService interface {
	Delete(context.Context, uuid.UUID) error
}

// RegisterUpdate exposes the presence-aware scalar portion of PUT. Topology
// arrays are rejected by the writer until reconciliation is available.
func RegisterUpdate(api huma.API, updater interface {
	UpdateFields(context.Context, uuid.UUID, input.Update) error
}, reader readService) {
	op := huma.Operation{OperationID: "updateCascade", Method: http.MethodPut, Path: "/api/cascades/{id}", Summary: "Update a cascade", Tags: []string{"cascades"}}
	huma.Register(api, op, func(ctx context.Context, in *cascadeMediaItem) (*cascadeReply, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok || len(raw) == 0 {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "request body is required"))
		}
		patch, err := input.ParseUpdate(raw)
		if err != nil {
			var bad *input.ValidationError
			if errors.As(err, &bad) {
				answer := httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", bad.Error()))
				answer.Body["issues"] = bad.Issues
				return nil, fmt.Errorf("validate cascade update: %w", answer)
			}
			return nil, fmt.Errorf("parse cascade update: %w", err)
		}
		if err := updater.UpdateFields(ctx, id, patch); errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Cascade", in.ID)
		} else if errors.Is(err, ErrRegionChanged) {
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("REGIONAL_DIRECTION_CONFLICT", "Use the regional pool change for a managed direction."))
		} else if err != nil {
			if answer := dedicatedNodeConflict(err); answer != nil {
				return nil, answer
			}
			var capability *CapabilityError
			if errors.As(err, &capability) {
				return nil, &httpjson.Answer{Status: capability.Status, Body: capability.Body}
			}
			return nil, fmt.Errorf("update cascade: %w", err)
		}
		cascade, err := reader.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read updated cascade: %w", err)
		}
		return replyCascade(in.Accept, cascade), nil
	})
	path := api.OpenAPI().Paths[op.Path]
	path.Put = documentCascadeWrite(path.Put, false)
	documentCascadeReply[Cascade, greCascade](api, path.Put, "200")
}

// Register adds the module's routes.
func Register(api huma.API, s readService) {
	huma.Register(api, huma.Operation{
		OperationID: "listCascades",
		Method:      http.MethodGet,
		Path:        "/api/cascades",
		Summary:     "The cascades, oldest first",
		Tags:        []string{"cascades"},
	}, func(ctx context.Context, in *cascadeMediaRequest) (*cascadeReply, error) {
		cascades, err := s.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("list cascades: %w", err)
		}
		return replyCascadeList(in.Accept, cascades), nil
	})
	documentCascadeReply[listBody, greListBody](api, api.OpenAPI().Paths["/api/cascades"].Get, "200")
	huma.Register(api, huma.Operation{
		OperationID: "getCascade",
		Method:      http.MethodGet,
		Path:        "/api/cascades/{id}",
		Summary:     "One cascade",
		Tags:        []string{"cascades"},
	}, func(ctx context.Context, in *cascadeMediaItem) (*cascadeReply, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		cascade, err := s.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Cascade", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("read cascade: %w", err)
		}
		return replyCascade(in.Accept, cascade), nil
	})
	documentCascadeReply[Cascade, greCascade](api, api.OpenAPI().Paths["/api/cascades/{id}"].Get, "200")
}

// RegisterDelete adds the destructive cascade operation to the authenticated
// operator group. It deliberately maps policy references before generic errors
// so the UI can name the conflicting policies.
func RegisterDelete(api huma.API, s deleteService) {
	huma.Register(api, huma.Operation{
		OperationID:   "deleteCascade",
		Method:        http.MethodDelete,
		Path:          "/api/cascades/{id}",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"cascades"},
	}, func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		err := s.Delete(ctx, id)
		var conflict *DirectionInUseError
		if errors.As(err, &conflict) {
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("DIRECTION_IN_USE_BY_POLICY", conflict.Error()))
		}
		if errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Cascade", in.ID)
		}
		if err != nil {
			return nil, fmt.Errorf("delete cascade: %w", err)
		}
		return &struct{}{}, nil
	})
}

// RegisterCreate runs after authentication, HTTP body parsing and write-scope checks.
func RegisterCreate(api huma.API, writer interface {
	CreateAndRead(context.Context, input.Create) (Cascade, error)
}, audit func(context.Context, string, *Cascade, error)) {
	op := huma.Operation{OperationID: "createCascade", Method: http.MethodPost, Path: "/api/cascades",
		DefaultStatus: http.StatusCreated, Summary: "Create a cascade", Tags: []string{"cascades"}}
	huma.Register(api, op, func(ctx context.Context, req *cascadeMediaRequest) (*cascadeReply, error) {
		raw, _ := httpjson.ParsedJSON(ctx)
		in, err := input.Parse(raw)
		if err != nil {
			var bad *input.ValidationError
			if !errors.As(err, &bad) {
				return nil, fmt.Errorf("parse cascade creation: %w", err)
			}
			answer := httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", bad.Error()))
			answer.Body["issues"] = bad.Issues
			return nil, fmt.Errorf("create cascade response: %w", answer)
		}
		created, err := writer.CreateAndRead(ctx, in)
		if err != nil {
			reply := createFailure(in.Name, err)
			audit(ctx, in.Name, nil, reply)
			return nil, reply
		}
		audit(ctx, in.Name, &created, nil)
		return replyCascade(req.Accept, created), nil
	})
	path := api.OpenAPI().Paths[op.Path]
	path.Post = documentCascadeWrite(path.Post, true)
	documentCascadeReply[Cascade, greCascade](api, path.Post, "201")
}

func dedicatedNodeConflict(err error) *httpjson.Answer {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_node_cascade_conflict" {
		return nil
	}
	return httpjson.Refused(http.StatusConflict,
		kernel.Refuse("DEDICATED_NODE_CONFLICT", "A dedicated node cannot be used in a cascade."))
}

func createFailure(name string, err error) error {
	if answer := dedicatedNodeConflict(err); answer != nil {
		return answer
	}
	var capability *CapabilityError
	var policy *EntryPolicyNotFoundError
	var occupied *NodeInOtherCascadeError
	var ports *LinkPortInUseError
	var invalid *invalidCreateInput
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &capability):
		return &httpjson.Answer{Status: capability.Status, Body: capability.Body}
	case errors.As(err, &policy):
		return &httpjson.Answer{Status: http.StatusBadRequest, Body: map[string]any{
			"error": "ENTRY_POLICY_NOT_FOUND", "policyId": policy.PolicyID,
			"message": fmt.Sprintf("Route policy %s does not exist, so it cannot be this cascade's entry policy", policy.PolicyID),
		}}
	case errors.As(err, &occupied):
		return &httpjson.Answer{Status: http.StatusConflict, Body: map[string]any{
			"error":    "NODE_IN_OTHER_CASCADE",
			"message":  fmt.Sprintf("Node \"%s\" is already in the enabled cascade \"%s\". A node carries one enabled cascade: take it out of that one, or switch that one off, then save again.", occupied.NodeName, occupied.CascadeName),
			"nodeName": occupied.NodeName, "cascadeId": occupied.CascadeID, "cascadeName": occupied.CascadeName,
		}}
	case errors.As(err, &ports):
		conflicts := make([]map[string]any, 0, len(ports.Conflicts))
		var names []string
		for _, p := range ports.Conflicts {
			conflicts = append(conflicts, map[string]any{"nodeName": p.NodeName, "port": p.Port, "transport": p.Transport, "profileName": p.ProfileName})
			names = append(names, fmt.Sprintf("node \"%s\" port %d/%s (profile \"%s\")", p.NodeName, p.Port, strings.ToUpper(p.Transport), p.ProfileName))
		}
		return &httpjson.Answer{Status: http.StatusConflict, Body: map[string]any{
			"error": "LINK_PORT_IN_USE", "conflicts": conflicts,
			"message": "The inter-hop link ports this cascade needs are already taken: " + strings.Join(names, "; ") + ". Link ports are assigned automatically from 24000 up; move those profiles to another port and save again.",
		}}
	case errors.As(err, &invalid):
		return &httpjson.Answer{Status: http.StatusBadRequest, Body: map[string]any{"error": "INVALID", "message": invalid.Error()}}
	case errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.TableName == "cascades" && pgErr.ConstraintName == "cascades_name_key":
		return &httpjson.Answer{Status: http.StatusConflict, Body: map[string]any{"error": "CONFLICT", "message": fmt.Sprintf("Cascade name \"%s\" is already in use", name)}}
	default:
		return err
	}
}
