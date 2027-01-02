package tokens

import (
	"context"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"net/http"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type tokenID struct {
	ID string `path:"id"`
}
type oneResponse struct{ Body Public }
type issuedResponse struct{ Body Created }
type listResponse struct {
	Body struct {
		Tokens []Public `json:"tokens"`
	}
}
type selection struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
}
type catalogResponse struct {
	Body struct {
		Editable   bool        `json:"editable"`
		Monitoring []string    `json:"monitoring"`
		Operations []selection `json:"operations"`
	}
}

func internalError() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}

func operatorOperation(id, method, suffix, summary string) huma.Operation {
	return huma.Operation{OperationID: id, Method: method, Path: "/api/api-tokens" + suffix, Summary: summary, Tags: []string{"api-tokens"}}
}

func readID(in *tokenID) (uuid.UUID, *httpjson.Answer) {
	id, refused := httpjson.ParsePermissiveUUID("id", in.ID)
	if refused != nil {
		return uuid.Nil, httpjson.Refused(400, refused)
	}
	return id, nil
}

func mutationError(refused *httpjson.Answer, err error) error {
	if err != nil {
		return internalError()
	}
	if refused != nil {
		return refused
	}
	return nil
}

// Register mounts the token-management routes on an administrator session group.
func Register(read, write huma.API, s *Store) {
	huma.Register(read, operatorOperation("listTokenOperations", "GET", "/operations", "Read selectable operator actions"), func(context.Context, *struct{}) (*catalogResponse, error) {
		out := &catalogResponse{}
		out.Body.Editable = true
		selected, monitor := auth.SelectableOperations()
		out.Body.Monitoring = monitor
		out.Body.Operations = make([]selection, 0, len(selected))
		for _, id := range selected {
			out.Body.Operations = append(out.Body.Operations, selection{id, auth.OperationScope(id)})
		}
		return out, nil
	})
	huma.Register(read, operatorOperation("listAPITokens", "GET", "", "Read API token metadata"), func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		rows, err := s.lookup(ctx, nil)
		if err != nil {
			return nil, internalError()
		}
		out := &listResponse{}
		out.Body.Tokens = rows
		return out, nil
	})
	huma.Register(read, operatorOperation("getAPIToken", "GET", "/{id}", "Read API token metadata by ID"), func(ctx context.Context, in *tokenID) (*oneResponse, error) {
		id, bad := readID(in)
		if bad != nil {
			return nil, bad
		}
		rows, err := s.lookup(ctx, &id)
		if err != nil {
			return nil, internalError()
		}
		if len(rows) == 0 {
			return nil, missing()
		}
		return &oneResponse{rows[0]}, nil
	})
	create := operatorOperation("createAPIToken", "POST", "", "Issue an API token")
	create.DefaultStatus = http.StatusCreated
	huma.Register(write, create, func(ctx context.Context, _ *struct{}) (*issuedResponse, error) {
		input, bad := readEdit(ctx, true)
		if bad != nil {
			return nil, bad
		}
		principal, ok := kernel.ActingPrincipal(ctx)
		if !ok || principal.Token != nil {
			return nil, internalError()
		}
		admin, err := uuid.Parse(principal.AdminID)
		if err != nil {
			return nil, internalError()
		}
		out, refused, err := s.create(ctx, admin, input)
		if failure := mutationError(refused, err); failure != nil {
			return nil, failure
		}
		return &issuedResponse{out}, nil
	})
	huma.Register(write, operatorOperation("updateAPIToken", "PUT", "/{id}", "Change an API token at its current revision"), func(ctx context.Context, in *tokenID) (*oneResponse, error) {
		id, bad := readID(in)
		if bad != nil {
			return nil, bad
		}
		input, bad := readEdit(ctx, false)
		if bad != nil {
			return nil, bad
		}
		out, refused, err := s.update(ctx, id, in.ID, input)
		if failure := mutationError(refused, err); failure != nil {
			return nil, failure
		}
		return &oneResponse{out}, nil
	})
	collection := write.OpenAPI().Paths[create.Path]
	collection.Post = documentTokenWrite(collection.Post, true)
	item := write.OpenAPI().Paths[create.Path+"/{id}"]
	item.Put = documentTokenWrite(item.Put, false)
	remove := operatorOperation("revokeAPIToken", "DELETE", "/{id}", "Revoke an API token")
	remove.DefaultStatus = http.StatusNoContent
	huma.Register(write, remove, func(ctx context.Context, in *tokenID) (*struct{}, error) {
		id, bad := readID(in)
		if bad != nil {
			return nil, bad
		}
		refused, err := s.remove(ctx, id, in.ID)
		return nil, mutationError(refused, err)
	})
}
