package bindings

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listBody struct {
	Bindings []Binding `json:"bindings"`
}

type listOutput struct {
	Body listBody
}

type portBody struct {
	Port int32 `json:"port"`
}

type portOutput struct {
	Body portBody
}

type oneInput struct {
	ID string `path:"id"`
}

type oneOutput struct {
	Body Binding
}

type createWriter interface {
	Create(context.Context, CreateInput) (Binding, error)
}

type updateWriter interface {
	Update(context.Context, uuid.UUID, UpdateInput) (Binding, error)
}

type createOutput struct{ Body Binding }

// RegisterCreate adds POST /api/bindings. It is separate from Register so the
// app can attach the transactional writer only after its Fleet dependencies are
// assembled.
func RegisterCreate(api huma.API, w createWriter) {
	op := huma.Operation{OperationID: "createBinding", Method: http.MethodPost, Path: "/api/bindings", DefaultStatus: http.StatusCreated, Tags: []string{"bindings"}}
	huma.Register(api, op, func(ctx context.Context, _ *struct{}) (*createOutput, error) {
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok || len(raw) == 0 {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "body is required"))
		}
		in, err := ParseCreate(raw)
		if err != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", err.Error()))
		}
		row, err := w.Create(ctx, in)
		if errors.Is(err, ErrProfileNotFound) {
			return nil, httpjson.MissingID("Profile", in.ProfileID.String())
		}
		if errors.Is(err, ErrNodeNotFound) {
			return nil, httpjson.MissingID("Node", in.NodeID.String())
		}
		var conflict *PortConflict
		if errors.As(err, &conflict) {
			return nil, &httpjson.Answer{Status: http.StatusConflict, Body: map[string]any{
				"error": "PORT_TAKEN_PROFILE", "message": conflict.Error(), "conflicts": []map[string]any{{"kind": "profile", "name": conflict.Name, "port": conflict.Port, "transport": conflict.Transport}},
			}}
		}
		var refused *hostcreate.Refusal
		if errors.As(err, &refused) {
			return nil, &httpjson.Answer{Status: refused.Status, Body: refused.Body}
		}
		var core *fleet.CoreGateError
		if errors.As(err, &core) {
			return nil, &httpjson.Answer{Status: http.StatusConflict, Body: core.Body}
		}
		if err != nil {
			return nil, &httpjson.Answer{Status: http.StatusInternalServerError, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
		}
		return &createOutput{Body: row}, nil
	})
	path := api.OpenAPI().Paths[op.Path]
	path.Post = documentBindingWrite(path.Post, bindingCreateRequestBody())
}

// RegisterUpdate adds PUT /api/bindings/{id}. It is separate from Register so
// the app can attach the transactional writer after Fleet dependencies exist.
func RegisterUpdate(api huma.API, w updateWriter) {
	op := huma.Operation{OperationID: "updateBinding", Method: http.MethodPut, Path: "/api/bindings/{id}", Tags: []string{"bindings"}}
	huma.Register(api, op, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		raw, ok := httpjson.ParsedJSON(ctx)
		if !ok || len(raw) == 0 {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", "body is required"))
		}
		patch, err := ParseUpdate(raw)
		if err != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", err.Error()))
		}
		row, err := w.Update(ctx, id, patch)
		if errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Binding", in.ID)
		}
		var conflict *PortConflict
		if errors.As(err, &conflict) {
			return nil, &httpjson.Answer{Status: http.StatusConflict, Body: map[string]any{
				"error": "PORT_TAKEN_PROFILE", "message": conflict.Error(), "conflicts": []map[string]any{{"kind": "profile", "name": conflict.Name, "port": conflict.Port, "transport": conflict.Transport}},
			}}
		}
		var refused *hostcreate.Refusal
		if errors.As(err, &refused) {
			return nil, &httpjson.Answer{Status: refused.Status, Body: refused.Body}
		}
		var core *fleet.CoreGateError
		if errors.As(err, &core) {
			return nil, &httpjson.Answer{Status: http.StatusConflict, Body: core.Body}
		}
		if err != nil {
			return nil, &httpjson.Answer{Status: http.StatusInternalServerError, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
		}
		return &oneOutput{Body: row}, nil
	})
	path := api.OpenAPI().Paths[op.Path]
	path.Put = documentBindingWrite(path.Put, bindingUpdateRequestBody())
}

func documentBindingWrite(op *huma.Operation, body *huma.RequestBody) *huma.Operation {
	documented := *op
	documented.RequestBody = body
	return &documented
}

func bindingCreateRequestBody() *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{
		Type: "object", Required: []string{"profileId", "nodeId", "port"},
		Properties: map[string]*huma.Schema{
			"profileId":  {Type: "string", Format: "uuid"},
			"nodeId":     {Type: "string", Format: "uuid"},
			"port":       {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)},
			"publicHost": {Type: "string", Pattern: bindingPublicHostPattern(), MaxLength: new(253)},
			"publicPort": {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)},
			"overrides":  {Type: "object", AdditionalProperties: true},
			"enabled":    {Type: "boolean", Default: true},
		},
	}}}}
}

func bindingUpdateRequestBody() *huma.RequestBody {
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{
		Type: "object", Properties: map[string]*huma.Schema{
			"port":       {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)},
			"publicHost": {Type: "string", Pattern: bindingPublicHostPattern(), MaxLength: new(253), Nullable: true},
			"publicPort": {Type: "integer", Minimum: new(1.0), Maximum: new(65535.0), Nullable: true},
			"overrides":  {Type: "object", AdditionalProperties: true, Nullable: true},
			"enabled":    {Type: "boolean"},
		},
	}}}}
}

func bindingPublicHostPattern() string {
	return "^$|" + publicHostRE.String()
}

// Register adds the module's routes. The static next-free-port wins over {id}, as in
// the old router.
func Register(api huma.API, s *Service) {
	huma.Register(api, huma.Operation{
		OperationID: "listBindings",
		Method:      http.MethodGet,
		Path:        "/api/bindings",
		Parameters:  []*huma.Param{httpjson.StringParam("nodeId", false), httpjson.StringParam("profileId", false)},
		Summary:     "The bindings by node and port, without deleted nodes",
		Tags:        []string{"bindings"},
	}, func(ctx context.Context, in *httpjson.Query) (*listOutput, error) {
		var check httpjson.Check
		nodeID := in.UUID(&check, "nodeId", false)
		profileID := in.UUID(&check, "profileId", false)
		if refusal := check.Refusal(); refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		list, err := s.List(ctx, nodeID, profileID)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: listBody{Bindings: list}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "nextFreePort",
		Method:      http.MethodGet,
		Path:        "/api/bindings/next-free-port",
		Parameters:  []*huma.Param{httpjson.StringParam("nodeId", true)},
		Summary:     "A free listen port for a new binding on the node",
		Tags:        []string{"bindings"},
	}, func(ctx context.Context, in *httpjson.Query) (*portOutput, error) {
		var check httpjson.Check
		nodeID := in.UUID(&check, "nodeId", true)
		if refusal := check.Refusal(); refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		port, err := s.NextFreePort(ctx, *nodeID)
		if err != nil {
			return nil, err
		}
		return &portOutput{Body: portBody{Port: port}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getBinding",
		Method:      http.MethodGet,
		Path:        "/api/bindings/{id}",
		Summary:     "One binding",
		Tags:        []string{"bindings"},
	}, func(ctx context.Context, in *oneInput) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		b, err := s.Get(ctx, id)
		if r := (*kernel.Refusal)(nil); errors.As(err, &r) && r.Code == CodeNotFound {
			return nil, httpjson.MissingID("Binding", in.ID)
		}
		if err != nil {
			return nil, err
		}
		return &oneOutput{Body: b}, nil
	})
}

func RegisterDelete(api huma.API, w *DeleteWriter) {
	huma.Register(api, huma.Operation{OperationID: "deleteBinding", Method: http.MethodDelete, Path: "/api/bindings/{id}", DefaultStatus: http.StatusNoContent, Tags: []string{"bindings"}}, func(ctx context.Context, in *oneInput) (*struct{}, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		if err := w.Delete(ctx, id); errors.Is(err, ErrNoRow) {
			return nil, httpjson.MissingID("Binding", in.ID)
		} else if err != nil {
			var denied *kernel.Refusal
			if errors.As(err, &denied) {
				return nil, httpjson.Refused(http.StatusConflict, denied)
			}
			return nil, &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
		}
		return nil, nil
	})
}

// RegisterHostReorder uses the API's usual authentication and body parser.
func RegisterHostReorder(api huma.API, s *HostOrder) {
	ids := &huma.Schema{Type: "array", MinItems: new(1), MaxItems: new(64), Items: &huma.Schema{Type: "string", Format: "uuid"}}
	body := &huma.Schema{Type: "object", Required: []string{"hostIds"}, Properties: map[string]*huma.Schema{"hostIds": ids}}
	op := huma.Operation{
		OperationID: "reorderHosts", Method: http.MethodPut, Path: "/api/hosts/reorder",
		Summary: "Set priorities of the supplied hosts", Tags: []string{"hosts"},
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{"application/json": {Schema: body}}},
	}
	huma.Register(api, op, func(ctx context.Context, _ *struct{}) (*reorderedHosts, error) {
		v, ok := httpjson.ParsedBody(ctx)
		if !ok {
			return nil, hostOrderFailure()
		}
		ids, raw, bad := hostOrderIDs(v)
		if bad != nil {
			return nil, bad
		}
		hosts, err := s.reorder(ctx, ids, raw)
		var missing *missingHost
		if errors.As(err, &missing) {
			return nil, httpjson.MissingID("Host", missing.id)
		}
		if err != nil {
			return nil, hostOrderFailure()
		}
		out := &reorderedHosts{}
		out.Body.Hosts = hosts
		return out, nil
	})
}
func hostOrderFailure() *httpjson.Answer {
	return &httpjson.Answer{Status: 500, Body: map[string]any{"error": "INTERNAL_ERROR", "message": "Internal server error"}}
}
