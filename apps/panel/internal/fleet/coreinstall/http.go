package coreinstall

import (
	"context"
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"net/http"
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

func publicOperation(r Record) map[string]any {
	out := map[string]any{"id": r.ID, "status": r.Status, "confirmedByAgent": r.Accepted, "version": r.CurrentVersion, "toolsVersion": r.CurrentToolsVersion, "code": r.Code, "agentReachable": r.CurrentReachable}
	var intent map[string]any
	if json.Unmarshal(r.Intent, &intent) == nil {
		for k, v := range intent {
			out[k] = v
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
