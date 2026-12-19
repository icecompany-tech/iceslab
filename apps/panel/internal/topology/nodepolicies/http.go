package nodepolicies

import (
	"context"
	"errors"
	"fmt"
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
			return nil, fmt.Errorf("read node policy: %w", err)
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
			return nil, fmt.Errorf("read node policy: %w", err)
		}
		return &oneOutput{Body: policy}, nil
	})
}

func RegisterWrites(api huma.API, w *Writer) {
	const base = "/api/node-policies"
	save := func(ctx context.Context, id *uuid.UUID, raw string) (*oneOutput, error) {
		b, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, errors.New("missing policy request body middleware")
		}
		in, ref := parsePolicy(b, id == nil)
		if ref != nil {
			return nil, httpjson.Refused(400, ref)
		}
		p, err := w.write(ctx, id, raw, in, false)
		if err != nil {
			return nil, writeFailure(err)
		}
		return &oneOutput{Body: p}, nil
	}
	op := func(method, path, id string, status int) huma.Operation {
		o := huma.Operation{OperationID: id, Method: method, Path: path, Tags: []string{"node-policies"}, DefaultStatus: status, SkipValidateBody: true, SkipValidateParams: true}
		if method != "DELETE" {
			o.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: policyBodySchema(method == "POST")}}}
		}
		return o
	}
	huma.Register(api, op("POST", base, "createNodePolicy", 201), func(ctx context.Context, _ *struct{}) (*oneOutput, error) { return save(ctx, nil, "") })
	huma.Register(api, op("PUT", base+"/{id}", "updateNodePolicy", 200), func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, ref := httpjson.ParseUUID("id", in.ID)
		if ref != nil {
			return nil, httpjson.Refused(400, ref)
		}
		return save(ctx, &id, in.ID)
	})
	huma.Register(api, op("DELETE", base+"/{id}", "deleteNodePolicy", 204), func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, ref := httpjson.ParseUUID("id", in.ID)
		if ref != nil {
			return nil, httpjson.Refused(400, ref)
		}
		if _, err := w.write(ctx, &id, in.ID, edit{}, true); err != nil {
			return nil, writeFailure(err)
		}
		return nil, nil
	})
}
func writeFailure(err error) error {
	var ref *kernel.Refusal
	if !errors.As(err, &ref) {
		return err
	}
	status := 409
	switch ref.Code {
	case "NOT_FOUND":
		status = 404
	case "DIRECTION_NOT_FOUND":
		status = 400
	}
	return fmt.Errorf("policy request refused: %w", httpjson.Refused(status, ref))
}

func policyBodySchema(create bool) *huma.Schema {
	stringList := func(n, size int) *huma.Schema {
		return &huma.Schema{Type: "array", MaxItems: new(n), Items: &huma.Schema{Type: "string", MinLength: new(1), MaxLength: new(size)}}
	}
	match := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"domain": stringList(200, 253), "ip": stringList(200, 253), "port": {Type: "string", MaxLength: new(64), Nullable: true},
		"protocol": {Type: "array", MaxItems: new(16), Items: &huma.Schema{Type: "string", Enum: []any{"http", "tls", "quic", "bittorrent"}}},
		"network":  {Type: "string", Nullable: true, Enum: []any{"tcp", "udp", "tcp,udp", nil}},
	}}
	action := &huma.Schema{Type: "object", Required: []string{"kind"}, Properties: map[string]*huma.Schema{
		"kind": {Type: "string", Enum: []any{"direct", "block", "warp", "cascade"}}, "directionId": {Type: "string", Format: "uuid", Nullable: true},
	}}
	rule := &huma.Schema{Type: "object", Required: []string{"action"}, Properties: map[string]*huma.Schema{
		"id": {Type: "string", Format: "uuid"}, "enabled": {Type: "boolean", Default: true}, "match": match, "action": action,
	}}
	s := &huma.Schema{Type: "object", Properties: map[string]*huma.Schema{
		"name": {Type: "string", MinLength: new(1), MaxLength: new(64)}, "description": {Type: "string", Nullable: true, MaxLength: new(500)},
		"rules": {Type: "array", MaxItems: new(200), Items: rule},
	}}
	if create {
		s.Required = []string{"name"}
	}
	return s
}
