package nodepolicies

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listBody struct {
	Policies []Policy `json:"policies"`
}

type listOutput struct {
	Body listBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Policy
}

type readService interface {
	List(context.Context) ([]Policy, error)
	Get(context.Context, uuid.UUID) (Policy, error)
}

// Register adds the module's routes.
func Register(api huma.API, s readService) {
	huma.Register(api, huma.Operation{
		OperationID: "listNodePolicies",
		Method:      http.MethodGet,
		Path:        "/api/node-policies",
		Summary:     "The node policies, by name",
		Tags:        []string{"node-policies"},
	}, func(ctx context.Context, _ *struct{}) (*listOutput, error) {
		policies, err := s.List(ctx)
		if err != nil {
			return nil, err
		}
		out := &listOutput{}
		out.Body.Policies = policies
		return out, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodePolicy",
		Method:      http.MethodGet,
		Path:        "/api/node-policies/{id}",
		Summary:     "One node policy",
		Tags:        []string{"node-policies"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		policy, err := s.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Node policy", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: policy}, nil
	})
}
