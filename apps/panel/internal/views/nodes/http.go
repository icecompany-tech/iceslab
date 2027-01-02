package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listInput struct{ query url.Values }

// Resolve keeps the query as it came: zod tells empty from absent.
func (i *listInput) Resolve(ctx huma.Context) []error {
	i.query = httpjson.ParseQuery(ctx.URL().RawQuery)
	return nil
}

type listOutput struct{ Body Page }

type oneInput struct {
	ID string `path:"id"`
}

type cardOutput struct{ Body Card }

type syncOutput struct{ Body SyncStatus }

type secretBody struct {
	Secret *string `json:"secret"`
}

type secretOutput struct{ Body secretBody }

type connLogOutput struct{ Body json.RawMessage }

type exposureOutput struct{ Body Exposure }

type drawingOutput struct{ Body PolicyDrawing }

// readFilter is ListNodesQuerySchema (nodes.schemas.ts:215-220).
func readFilter(q url.Values) (fleet.NodeFilter, *kernel.Refusal) {
	var c httpjson.Check
	f := fleet.NodeFilter{Page: 1, Limit: 50}
	maxLimit := 100.0
	if q.Has("page") {
		if n, ok := c.Number("page", strings.Join(q["page"], ","), httpjson.NumberRules{Int: true, Positive: true}); ok {
			f.Page = int64(n)
		}
	}
	if q.Has("limit") {
		if n, ok := c.Number("limit", strings.Join(q["limit"], ","), httpjson.NumberRules{Int: true, Positive: true, Max: &maxLimit}); ok {
			f.Limit = int(n)
		}
	}
	if s, ok := optionalString(q, "status", &c); ok {
		if s != "" && c.Length("status", s, 0, 16) {
			f.Status = &s
		}
	}
	if region, ok := optionalString(q, "regionId", &c); ok {
		id, refusal := httpjson.ParseUUID("regionId", region)
		if refusal != nil {
			for _, issue := range refusal.Fields["issues"].([]any) {
				c.Issue(issue.(map[string]any))
			}
		} else {
			f.RegionID = &id
		}
	}
	return f, c.Refusal()
}

// Repeated query parameters are arrays in Fastify. A string schema rejects them.
func optionalString(q url.Values, key string, c *httpjson.Check) (string, bool) {
	values := q[key]
	switch len(values) {
	case 0:
		return "", false
	case 1:
		return values[0], true
	default:
		c.Issue(map[string]any{"code": "invalid_type", "expected": "string", "path": []string{key},
			"message": "Invalid input: expected string, received array"})
		return "", false
	}
}

func pathID(raw string) (uuid.UUID, error) {
	id, refusal := httpjson.ParseUUID("id", raw)
	if refusal != nil {
		return uuid.UUID{}, fmt.Errorf("parse node id: %w", httpjson.Refused(http.StatusBadRequest, refusal))
	}
	return id, nil
}

// refused answers a refusal with its route's status: 404 for no node, 409 for an
// agent to update, 502 for an agent that failed. Missing nodes echo the requested
// UUID; sync-status and policy-drawing return only the code.
func refused(err error, resource, requestedID string) error {
	var r *kernel.Refusal
	if !errors.As(err, &r) {
		return err
	}
	switch r.Code {
	case CodeUpdateAgent:
		return fmt.Errorf("node requires agent update: %w", httpjson.Refused(http.StatusConflict, r))
	case CodeNodeFailed:
		return fmt.Errorf("node agent failed: %w", httpjson.Refused(http.StatusBadGateway, r))
	}
	if r.Code != CodeNotFound {
		return err
	}
	if resource == "" {
		return &httpjson.Answer{Status: http.StatusNotFound, Body: map[string]any{"error": r.Code}}
	}
	return fmt.Errorf("node not found: %w", httpjson.MissingID(resource, requestedID))
}

// Register adds the routes, at the old addresses.
func Register(api huma.API, v *View) {
	huma.Register(api, huma.Operation{
		OperationID: "listNodes", Method: http.MethodGet, Path: "/api/nodes",
		Summary: "A page of the nodes", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *listInput) (*listOutput, error) {
		f, refusal := readFilter(in.query)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		page, err := v.List(ctx, f)
		if err != nil {
			return nil, err
		}
		return &listOutput{Body: page}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNode", Method: http.MethodGet, Path: "/api/nodes/{id}",
		Summary: "One node, with who lingers on it", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*cardOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		card, err := v.Get(ctx, id)
		if err != nil {
			return nil, refused(err, "Node", in.ID)
		}
		return &cardOutput{Body: card}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodeSyncStatus", Method: http.MethodGet, Path: "/api/nodes/{id}/sync-status",
		Summary: "Whether the node runs the config it should", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*syncOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		s, err := v.SyncStatus(ctx, id)
		if err != nil {
			return nil, refused(err, "", in.ID)
		}
		return &syncOutput{Body: s}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodeChainSecret", Method: http.MethodGet, Path: "/api/nodes/{id}/chain-secret",
		Summary: "The node's chain secret, for acceptance on a stand", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*secretOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		s, err := v.ChainSecret(ctx, id)
		if err != nil {
			return nil, refused(err, "Node", in.ID)
		}
		return &secretOutput{Body: secretBody{Secret: s}}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodeConnLog", Method: http.MethodGet, Path: "/api/nodes/{id}/conn-log",
		Summary: "The connection lines an older agent left in the node's logs", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*connLogOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		answer, err := v.ConnLog(ctx, id)
		if err != nil {
			return nil, refused(err, "node", in.ID)
		}
		return &connLogOutput{Body: answer}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "clearNodeConnLog", Method: http.MethodPost, Path: "/api/nodes/{id}/conn-log/clear",
		Summary: "Clear connection lines left in the node's logs", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*connLogOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		answer, err := v.ClearConnLog(ctx, id)
		if err != nil {
			return nil, refused(err, "node", in.ID)
		}
		return &connLogOutput{Body: answer}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodePolicyDrawing", Method: http.MethodGet, Path: "/api/nodes/{id}/policy-drawing",
		Summary: "Which rules of the node's policy a push leaves out here, and why", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*drawingOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		d, err := v.PolicyDrawing(ctx, id)
		if err != nil {
			return nil, refused(err, "", in.ID)
		}
		return &drawingOutput{Body: d}, nil
	})
	huma.Register(api, huma.Operation{
		OperationID: "getNodeExposure", Method: http.MethodGet, Path: "/api/nodes/{id}/exposure",
		Summary: "The ports ufw allows on the node beyond those expected", Tags: []string{"nodes"},
	}, func(ctx context.Context, in *oneInput) (*exposureOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		e, err := v.Exposure(ctx, id)
		if err != nil {
			return nil, err
		}
		return &exposureOutput{Body: e}, nil
	})
}

func RegisterAddressInventory(api huma.API, reader addressInventoryReader, clock kernel.Clock) {
	huma.Register(api, huma.Operation{
		OperationID: "getNodeAddressInventory", Method: http.MethodGet, Path: "/api/nodes/{id}/address-inventory",
		Summary:     "Read the node's most recent address inventory",
		Description: "Requires an interactive operator session. API tokens cannot read this inventory.",
		Tags:        []string{"nodes"}, Errors: []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound},
	}, func(ctx context.Context, in *oneInput) (*addressInventoryOutput, error) {
		id, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		inventory, exists, err := reader.Read(ctx, id, clock.Now())
		if err != nil {
			return nil, fmt.Errorf("read node address inventory: %w", err)
		}
		if !exists {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		return inventoryOutput(inventory), nil
	})
}

func inventoryOutput(inventory addressinventory.Inventory) *addressInventoryOutput {
	return &addressInventoryOutput{
		CacheControl: "no-store", Body: inventory, Generation: inventory.Generation,
		Revision: inventory.Revision, ExpectationVersion: inventory.ExpectationVersion,
	}
}

type addressExpectationInput struct {
	ID        string `path:"id"`
	AddressID string `path:"addressId"`
	Body      struct {
		Generation         string `json:"generation" format:"uuid"`
		Revision           string `json:"revision" pattern:"^[1-9][0-9]{0,19}$"`
		ExpectationVersion string `json:"expectationVersion" pattern:"^(0|[1-9][0-9]{0,18})$"`
		ExpectedIP         string `json:"expectedIp" maxLength:"45" doc:"Canonical public IP, or the empty string to clear."`
	}
}

func RegisterAddressExpectation(api huma.API, apply func(context.Context, addressinventory.ExpectationChange) (addressinventory.Inventory, error)) {
	huma.Register(api, huma.Operation{
		OperationID: "setNodeAddressExpectation", Method: http.MethodPut,
		Path: "/api/nodes/{id}/address-inventory/{addressId}/expectation", Tags: []string{"nodes"},
		Summary:     "Set or clear the expected public IP",
		Description: "Requires a same-origin interactive administrator session cookie. Copy the generation, revision and expectation version from the inventory response headers.",
		Errors:      []int{400, 401, 403, 404, 409, 413, 415},
	}, func(ctx context.Context, in *addressExpectationInput) (*addressInventoryOutput, error) {
		node, err := pathID(in.ID)
		if err != nil {
			return nil, err
		}
		address, err := pathID(in.AddressID)
		if err != nil {
			return nil, err
		}
		generation, err := uuid.Parse(in.Body.Generation)
		revision, revisionErr := strconv.ParseUint(in.Body.Revision, 10, 64)
		version, versionErr := strconv.ParseInt(in.Body.ExpectationVersion, 10, 64)
		if err != nil || generation == uuid.Nil || generation.String() != in.Body.Generation ||
			revisionErr != nil || revision == 0 || strconv.FormatUint(revision, 10) != in.Body.Revision ||
			versionErr != nil || version < 0 || strconv.FormatInt(version, 10) != in.Body.ExpectationVersion ||
			!addressinventory.ValidExpectationIP(in.Body.ExpectedIP) {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("INVALID_ADDRESS_EXPECTATION", "Expected a canonical public IP or an empty string and valid inventory versions"))
		}
		inventory, err := apply(ctx, addressinventory.ExpectationChange{
			Node: node, Address: address, Generation: generation, Revision: in.Body.Revision, Version: version, IP: in.Body.ExpectedIP,
		})
		switch {
		case errors.Is(err, addressinventory.ErrInvalidExpectationIP):
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("INVALID_ADDRESS_EXPECTATION", "Expected a canonical public IP or an empty string"))
		case errors.Is(err, addressinventory.ErrInventoryChanged):
			return nil, httpjson.Refused(http.StatusConflict, kernel.Refuse("ADDRESS_INVENTORY_CHANGED", "Refresh the address inventory before retrying"))
		case errors.Is(err, addressinventory.ErrAddressMissing):
			return nil, httpjson.MissingID("Address", in.AddressID)
		case err != nil:
			return nil, fmt.Errorf("update address expectation: %w", err)
		}
		return inventoryOutput(inventory), nil
	})
}
