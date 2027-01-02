package coreinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type pathInput struct {
	NodeID uuid.UUID `path:"nodeId"`
	ID     uuid.UUID `path:"id"`
}
type nodePathInput struct {
	NodeID uuid.UUID `path:"nodeId"`
}
type operationsOutput struct {
	Body struct {
		Operations []map[string]any `json:"operations"`
	}
}
type operationOutput struct{ Body map[string]any }

// CreateInput is the strict operator request for a binary or immutable recipe
// installation.
type createInput struct {
	NodeID uuid.UUID `path:"nodeId"`
}
type createOutput struct{ Body map[string]any }
type BinaryRequest struct {
	Engine    string          `json:"engine"`
	Release   string          `json:"release"`
	Recipe    json.RawMessage `json:"recipe"`
	RequestID uuid.UUID       `json:"requestId"`
	Confirmed bool            `json:"confirmed"`
}

// BinaryCreator is the application boundary around the transactional creator.
// Keeping it as a callback lets the HTTP package remain independent of the
// Fleet transport and makes malformed/auth tests cheap.
type BinaryCreator func(context.Context, uuid.UUID, BinaryRequest, kernel.Principal) (Record, error)

func publicOperation(r Record) map[string]any {
	out := map[string]any{"id": r.ID, "status": r.Status, "confirmedByAgent": r.Accepted, "version": r.CurrentVersion, "toolsVersion": r.CurrentToolsVersion, "code": nullableStringPtr(r.Code), "agentReachable": r.CurrentReachable, "createdAt": r.CreatedAt, "updatedAt": r.UpdatedAt}
	out["engine"] = r.Engine
	var intent struct {
		Release string          `json:"release"`
		Recipe  json.RawMessage `json:"recipe"`
	}
	if json.Unmarshal(r.Intent, &intent) == nil {
		if intent.Release != "" {
			out["release"] = intent.Release
		} else if len(intent.Recipe) != 0 {
			out["recipe"] = intent.Recipe
		}
	}
	return out
}

func RegisterReads(api huma.API, s *Store) {
	huma.Register(api, huma.Operation{OperationID: "listNodeCoreInstallations", Method: http.MethodGet, Path: "/api/nodes/{nodeId}/core-installations"}, func(ctx context.Context, in *nodePathInput) (*operationsOutput, error) {
		rows, e := s.ListNode(ctx, in.NodeID, 50)
		if e != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		out := &operationsOutput{}
		out.Body.Operations = make([]map[string]any, 0, len(rows))
		for _, r := range rows {
			out.Body.Operations = append(out.Body.Operations, publicOperation(r))
		}
		return out, nil
	})
	huma.Register(api, huma.Operation{OperationID: "getNodeCoreInstallation", Method: http.MethodGet, Path: "/api/nodes/{nodeId}/core-installations/{id}"}, func(ctx context.Context, in *pathInput) (*operationOutput, error) {
		r, ok, e := s.Get(ctx, in.NodeID, in.ID)
		if e != nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		if !ok {
			return nil, huma.Error404NotFound("INSTALL_NOT_FOUND")
		}
		return &operationOutput{Body: publicOperation(r)}, nil
	})
}

// RegisterCreate registers the operator POST without embedding transport
// credentials in the catalog package. Authentication and operation selection
// are supplied by the surrounding authenticated API group.
func RegisterCreate(api huma.API, create BinaryCreator) {
	op := huma.Operation{OperationID: "createNodeCoreInstallation", Method: http.MethodPost, Path: "/api/nodes/{nodeId}/core-installations", DefaultStatus: http.StatusAccepted, Summary: "Queue a verified core installation", Tags: []string{"nodes"}}
	huma.Register(api, op, func(ctx context.Context, in *createInput) (*createOutput, error) {
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok || len(raw) == 0 {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "request body is required"))
		}
		var req BinaryRequest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || req.Engine == "" || (req.Release == "" && len(req.Recipe) == 0) || (req.Release != "" && len(req.Recipe) != 0) || req.RequestID == uuid.Nil || !req.Confirmed {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "engine, release, requestId and confirmed are required"))
		}
		p, ok := kernel.ActingPrincipal(ctx)
		if !ok {
			return nil, httpjson.Refused(http.StatusUnauthorized, kernel.Refuse("UNAUTHORIZED", "Unauthorized"))
		}
		if create == nil {
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		res, err := create(ctx, in.NodeID, req, p)
		if err != nil {
			switch {
			case errors.Is(err, ErrInstallIDConflict):
				return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("INSTALL_ID_CONFLICT", "Installation request conflicts with an existing request"))
			case errors.Is(err, ErrInstallBusy):
				return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("NODE_INSTALL_BUSY", "Another installation is active on this node"))
			}
			var refusal *kernel.Refusal
			if errors.As(err, &refusal) {
				status := http.StatusConflict
				switch refusal.Code {
				case "NODE_NOT_FOUND":
					status = http.StatusNotFound
				case "NODE_UNREACHABLE":
					status = http.StatusServiceUnavailable
				case "VALIDATION_ERROR":
					status = http.StatusBadRequest
				}
				return nil, httpjson.Refused(status, refusal)
			}
			return nil, huma.Error500InternalServerError("Internal server error")
		}
		return &createOutput{Body: map[string]any{"operation": publicOperation(res)}}, nil
	})
	path := api.OpenAPI().Paths[op.Path]
	path.Post = documentCoreInstallWrite(path.Post, binaryRequestBody())
}

func documentCoreInstallWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func binaryRequestBody() *huma.RequestBody {
	common := map[string]*huma.Schema{
		"engine":    {Type: "string", MinLength: new(1)},
		"requestId": {Type: "string", Format: "uuid"},
		"confirmed": {Type: "boolean", Const: true},
	}
	release := map[string]*huma.Schema{}
	for k, v := range common {
		release[k] = v
	}
	release["release"] = &huma.Schema{Type: "string", MinLength: new(1)}
	recipe := map[string]*huma.Schema{}
	for k, v := range common {
		recipe[k] = v
	}
	recipe["recipe"] = &huma.Schema{}
	branch := func(properties map[string]*huma.Schema, required []string) *huma.Schema {
		return &huma.Schema{Type: "object", AdditionalProperties: false, Properties: properties, Required: required}
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{
		branch(release, []string{"engine", "release", "requestId", "confirmed"}),
		branch(recipe, []string{"engine", "recipe", "requestId", "confirmed"}),
	}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
