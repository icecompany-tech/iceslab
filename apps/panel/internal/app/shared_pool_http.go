package app

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

const (
	sharedPoolPath             = "/api/product-access/products/{id}/shared-pool"
	sharedPoolAvailabilityPath = sharedPoolPath + "/availability"
	sharedPoolMaxLimit         = 1_000_000
	sharedPoolMaxWeight        = 1_000
)

type sharedPoolView struct {
	ProductID   string                     `json:"productId" format:"uuid"`
	NodeID      string                     `json:"nodeId" format:"uuid"`
	Revision    int64                      `json:"revision"`
	Candidates  []sharedPoolCandidateView  `json:"candidates" nullable:"false"`
	Assignments []sharedPoolAssignmentView `json:"assignments" nullable:"false"`
}

type sharedPoolCandidateView struct {
	AddressID         string `json:"addressId" format:"uuid"`
	Weight            int    `json:"weight"`
	SoftLimit         int    `json:"softLimit"`
	HardLimit         int    `json:"hardLimit"`
	Healthy           bool   `json:"healthy"`
	Confirmed         bool   `json:"confirmed"`
	DedicatedConflict bool   `json:"-"`
	Assigned          int    `json:"assigned"`
}

type sharedPoolAvailabilityCandidateView struct {
	AddressID         string `json:"addressId" format:"uuid"`
	Weight            int    `json:"weight"`
	SoftLimit         int    `json:"softLimit"`
	HardLimit         int    `json:"hardLimit"`
	Healthy           bool   `json:"healthy"`
	Confirmed         bool   `json:"confirmed"`
	DedicatedConflict bool   `json:"dedicatedConflict,omitempty"`
	Assigned          int    `json:"assigned"`
}

type sharedPoolAvailabilityView struct {
	ProductID   string                                `json:"productId" format:"uuid"`
	NodeID      string                                `json:"nodeId" format:"uuid"`
	Revision    int64                                 `json:"revision"`
	Candidates  []sharedPoolAvailabilityCandidateView `json:"candidates" nullable:"false"`
	Assignments []sharedPoolAssignmentView            `json:"assignments" nullable:"false"`
}

type sharedPoolAssignmentView struct {
	UserID    string `json:"userId" format:"uuid"`
	SquadID   string `json:"squadId" format:"uuid"`
	AddressID string `json:"addressId" format:"uuid"`
}

type sharedPoolChange struct {
	Action           string
	ExpectedRevision int64
	SoftLimit        int
	HardLimit        int
	Candidates       []sharedPoolCandidateInput
	UserID           string
	SquadID          string
}

type sharedPoolCandidateInput struct {
	AddressID string
	Weight    int
	SoftLimit int
	HardLimit int
}

type sharedPoolProductInput struct {
	ProductID string `path:"id"`
}

type sharedPoolWriteInput struct {
	ProductID string `path:"id"`
	RawBody   []byte
}

type sharedPoolReply struct{ Body sharedPoolView }

type sharedPoolAvailabilityReply struct{ Body sharedPoolAvailabilityView }

func registerSharedPool(api huma.API, p Parts, pool *pgxpool.Pool, origin string) {
	registerSharedRecovery(api, p, pool, origin)
	registerSharedPoolRoutes(api, p, origin, func(ctx context.Context, id uuid.UUID, change *sharedPoolChange) (sharedPoolView, error) {
		return operateSharedPool(ctx, pool, id, change)
	})
}

func registerSharedPoolRoutes(api huma.API, p Parts, origin string, operate func(context.Context, uuid.UUID, *sharedPoolChange) (sharedPoolView, error)) {
	private := huma.NewGroup(api)
	private.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		ctx.SetHeader("Cache-Control", "private, no-store")
		next(ctx)
	})
	admin := authenticatedGroup(private, p.Auth, nil, coreReleaseAdmin)
	admin.UseMiddleware(productAccessGuard(origin))

	run := func(ctx context.Context, rawID string, change *sharedPoolChange) (*sharedPoolReply, error) {
		id, ok := sharedAuthorityUUID(rawID)
		if !ok {
			return nil, sharedPoolError(exitrights.ErrInvalidRequest)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		view, err := operate(ctx, id, change)
		if err != nil {
			return nil, sharedPoolError(err)
		}
		if view.Candidates == nil {
			view.Candidates = []sharedPoolCandidateView{}
		}
		if view.Assignments == nil {
			view.Assignments = []sharedPoolAssignmentView{}
		}
		return &sharedPoolReply{Body: view}, nil
	}

	huma.Register(admin, huma.Operation{
		OperationID: "getProductSharedPool", Method: http.MethodGet, Path: sharedPoolPath,
		Tags: []string{"product-access"}, Summary: "Read shared address reservations for a product",
		Description: "Requires an interactive administrator session. An eligible product without a pool returns revision 0 and empty arrays.",
		Errors:      []int{400, 401, 403, 409, 500},
	}, func(ctx context.Context, in *sharedPoolProductInput) (*sharedPoolReply, error) {
		return run(ctx, in.ProductID, nil)
	})
	limited := dedicatedPreviewError("Rate limit exceeded", "RATE_LIMITED")
	limited.Content["application/json"].Schema.Properties["retryAfterSeconds"] = &huma.Schema{Type: "integer"}
	limited.Headers = map[string]*huma.Header{"Retry-After": {Description: "Seconds to wait before retrying", Schema: &huma.Schema{Type: "integer"}}}
	huma.Register(admin, huma.Operation{
		OperationID: "getProductSharedPoolAvailability", Method: http.MethodGet, Path: sharedPoolAvailabilityPath,
		Tags: []string{"product-access"}, Summary: "Read shared address reservation availability for a product",
		Description: "Requires an administrator cookie session. Reports address conflicts in the current shared pool.",
		Security:    []map[string][]string{{"OperatorCookie": {}}},
		Responses: map[string]*huma.Response{
			"400": dedicatedPreviewError("Invalid shared pool request", "INVALID_SHARED_POOL"),
			"401": dedicatedPreviewError("Missing or invalid credentials", "UNAUTHORIZED"),
			"403": dedicatedPreviewError("Administrator cookie session required or shared pool access denied", "ADMIN_SESSION_REQUIRED", "FORBIDDEN"),
			"409": dedicatedPreviewError("Shared pool changed or a reservation is unavailable", "SHARED_POOL_CHANGED", "SHARED_POOL_UNAVAILABLE"),
			"429": limited,
			"500": dedicatedPreviewError("Cannot read the shared pool", "INTERNAL_ERROR"),
			"503": dedicatedPreviewError("Session or rate limit check unavailable", "AUTH_UNAVAILABLE", "GATE_UNAVAILABLE"),
		},
	}, func(ctx context.Context, in *sharedPoolProductInput) (*sharedPoolAvailabilityReply, error) {
		reply, err := run(ctx, in.ProductID, nil)
		if err != nil {
			return nil, err
		}
		pool := reply.Body
		view := sharedPoolAvailabilityView{
			ProductID: pool.ProductID, NodeID: pool.NodeID, Revision: pool.Revision, Assignments: pool.Assignments,
			Candidates: make([]sharedPoolAvailabilityCandidateView, 0, len(pool.Candidates)),
		}
		for _, candidate := range pool.Candidates {
			view.Candidates = append(view.Candidates, sharedPoolAvailabilityCandidateView(candidate))
		}
		return &sharedPoolAvailabilityReply{Body: view}, nil
	})
	huma.Register(admin, huma.Operation{
		OperationID: "putProductSharedPool", Method: http.MethodPut, Path: sharedPoolPath,
		Tags: []string{"product-access"}, Summary: "Configure, reserve or revoke a shared address slot",
		Description:  "Requires an interactive administrator session and a same-origin request. Reservations do not change traffic or subscriptions.",
		MaxBodyBytes: httpjson.BodyLimit, Errors: []int{400, 401, 403, 409, 413, 415, 500},
	}, func(ctx context.Context, in *sharedPoolWriteInput) (*sharedPoolReply, error) {
		change, ok := parseSharedPoolChange(in.RawBody)
		if !ok {
			return nil, sharedPoolError(exitrights.ErrInvalidRequest)
		}
		return run(ctx, in.ProductID, &change)
	})
	path := api.OpenAPI().Paths[sharedPoolPath]
	path.Put = documentNodeWrite(path.Put, sharedPoolRequestBody())
}

func parseSharedPoolChange(raw []byte) (sharedPoolChange, bool) {
	fields, ok := productAccessFields(raw)
	var change sharedPoolChange
	if !ok || json.Unmarshal(fields["action"], &change.Action) != nil ||
		json.Unmarshal(fields["expectedRevision"], &change.ExpectedRevision) != nil ||
		change.ExpectedRevision < 0 || change.ExpectedRevision == math.MaxInt64 {
		return sharedPoolChange{}, false
	}

	switch change.Action {
	case "configure":
		if len(fields) != 5 || !sharedPoolLimitPair(fields, &change.SoftLimit, &change.HardLimit) {
			return sharedPoolChange{}, false
		}
		var candidates []json.RawMessage
		if json.Unmarshal(fields["candidates"], &candidates) != nil || candidates == nil || (change.ExpectedRevision == 0 && len(candidates) == 0) {
			return sharedPoolChange{}, false
		}
		change.Candidates = make([]sharedPoolCandidateInput, 0, len(candidates))
		seen := make(map[string]bool, len(candidates))
		for _, rawCandidate := range candidates {
			candidate, ok := parseSharedPoolCandidate(rawCandidate)
			if !ok || seen[candidate.AddressID] {
				return sharedPoolChange{}, false
			}
			seen[candidate.AddressID] = true
			change.Candidates = append(change.Candidates, candidate)
		}
	case "assign":
		if change.ExpectedRevision == 0 || len(fields) != 4 ||
			!readSharedPoolID(fields["userId"], &change.UserID) || !readSharedPoolID(fields["squadId"], &change.SquadID) {
			return sharedPoolChange{}, false
		}
	case "revoke":
		if change.ExpectedRevision == 0 || len(fields) != 3 || !readSharedPoolID(fields["userId"], &change.UserID) {
			return sharedPoolChange{}, false
		}
	default:
		return sharedPoolChange{}, false
	}
	return change, true
}

func parseSharedPoolCandidate(raw json.RawMessage) (sharedPoolCandidateInput, bool) {
	fields, ok := productAccessFields(raw)
	var candidate sharedPoolCandidateInput
	if !ok || !readSharedPoolID(fields["addressId"], &candidate.AddressID) ||
		!readSharedPoolInt(fields["weight"], &candidate.Weight, sharedPoolMaxWeight) {
		return sharedPoolCandidateInput{}, false
	}
	if len(fields) != 2 && (len(fields) != 4 || !sharedPoolLimitPair(fields, &candidate.SoftLimit, &candidate.HardLimit)) {
		return sharedPoolCandidateInput{}, false
	}
	return candidate, true
}

func readSharedPoolID(raw json.RawMessage, out *string) bool {
	if json.Unmarshal(raw, out) != nil {
		return false
	}
	_, ok := sharedAuthorityUUID(*out)
	return ok
}

func readSharedPoolInt(raw json.RawMessage, out *int, max int) bool {
	return json.Unmarshal(raw, out) == nil && *out >= 1 && *out <= max
}

func sharedPoolLimitPair(fields map[string]json.RawMessage, soft, hard *int) bool {
	return readSharedPoolInt(fields["softLimit"], soft, sharedPoolMaxLimit) &&
		readSharedPoolInt(fields["hardLimit"], hard, sharedPoolMaxLimit) && *soft <= *hard
}

func sharedPoolError(err error) *httpjson.Answer {
	switch {
	case errors.Is(err, exitrights.ErrInvalidRequest):
		return createAnswer(http.StatusBadRequest, "INVALID_SHARED_POOL", "Invalid shared pool request")
	case errors.Is(err, exitrights.ErrNoAccess):
		return createAnswer(http.StatusForbidden, "FORBIDDEN", "Shared pool access denied")
	case errors.Is(err, exitrights.ErrConflict):
		return createAnswer(http.StatusConflict, "SHARED_POOL_CHANGED", "Reload the shared pool before editing")
	case errors.Is(err, exitrights.ErrUnavailable), errors.Is(err, exitrights.ErrLeaseConflict),
		errors.Is(err, exitrights.ErrCapacity), errors.Is(err, exitrights.ErrUnconfirmed):
		return createAnswer(http.StatusConflict, "SHARED_POOL_UNAVAILABLE", "Shared pool reservation is unavailable")
	default:
		return createAnswer(http.StatusInternalServerError, "INTERNAL_ERROR", "Internal server error")
	}
}

func sharedPoolRequestBody() *huma.RequestBody {
	id := &huma.Schema{Type: "string", Format: "uuid"}
	bounded := func(max int) *huma.Schema {
		return &huma.Schema{Type: "integer", Minimum: new(1.0), Maximum: new(float64(max))}
	}
	shape := func(action string, minRevision float64, extra map[string]*huma.Schema) *huma.Schema {
		properties := map[string]*huma.Schema{
			"action":           {Type: "string", Enum: []any{action}},
			"expectedRevision": {Type: "integer", Format: "int64", Minimum: &minRevision},
		}
		required := []string{"action", "expectedRevision"}
		for key, field := range extra {
			properties[key] = field
			required = append(required, key)
		}
		slices.Sort(required)
		return &huma.Schema{Type: "object", AdditionalProperties: false, Properties: properties, Required: required}
	}
	candidate := func(overrides bool) *huma.Schema {
		props := map[string]*huma.Schema{"addressId": id, "weight": bounded(sharedPoolMaxWeight)}
		required := []string{"addressId", "weight"}
		if overrides {
			props["softLimit"], props["hardLimit"] = bounded(sharedPoolMaxLimit), bounded(sharedPoolMaxLimit)
			required = append(required, "softLimit", "hardLimit")
		}
		return &huma.Schema{Type: "object", AdditionalProperties: false, Properties: props, Required: required}
	}
	configure := shape("configure", 0, map[string]*huma.Schema{
		"softLimit": bounded(sharedPoolMaxLimit), "hardLimit": bounded(sharedPoolMaxLimit),
		"candidates": {Type: "array", Items: &huma.Schema{OneOf: []*huma.Schema{candidate(false), candidate(true)}}, UniqueItems: true,
			Description: "Address IDs must be unique. A new pool requires at least one candidate. An explicit soft limit cannot exceed its hard limit."},
	})
	schema := &huma.Schema{OneOf: []*huma.Schema{
		configure,
		shape("assign", 1, map[string]*huma.Schema{"userId": id, "squadId": id}),
		shape("revoke", 1, map[string]*huma.Schema{"userId": id}),
	}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
