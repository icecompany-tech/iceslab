package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

const (
	maxDedicatedSeconds = math.MaxInt64 / int64(time.Second)
	maxDedicatedVersion = 1<<53 - 1
)

type dedicatedChange struct {
	revoke          bool
	productVersion  int64
	leaseVersion    int64
	node            uuid.UUID
	ttl, quarantine time.Duration
}

type dedicatedAssignmentView struct {
	LeaseVersion int64  `json:"leaseVersion" minimum:"0" maximum:"9007199254740991"`
	Version      int64  `json:"version"`
	Status       string `json:"status" enum:"unassigned,reserved,applying,active,paused,withdrawing,quarantine,released"`
}

func parseDedicatedAssignment(in *productAccessInput) (productAccessChange, bool) {
	var c productAccessChange
	id, valid := productAccessID(in.ID)
	f, ok := strictOperatorFields(in.RawBody, 6)
	var action, node string
	var seconds, quarantine int64
	if !valid || in.ID != id.String() || !ok || json.Unmarshal(f["action"], &action) != nil ||
		json.Unmarshal(f["expectedVersion"], &c.expected) != nil || c.expected <= 0 || c.expected >= maxDedicatedVersion {
		return productAccessChange{}, false
	}
	d := &dedicatedChange{}
	c.id, c.dedicated = id, d
	if action == "revoke" {
		d.revoke = true
		return c, len(f) == 3 && json.Unmarshal(f["expectedLeaseVersion"], &d.leaseVersion) == nil &&
			d.leaseVersion > 0 && d.leaseVersion < maxDedicatedVersion
	}
	if action != "reserve" || len(f) != 6 || json.Unmarshal(f["nodeId"], &node) != nil ||
		json.Unmarshal(f["expectedProductVersion"], &d.productVersion) != nil || d.productVersion <= 0 || d.productVersion > maxDedicatedVersion ||
		json.Unmarshal(f["ttlSeconds"], &seconds) != nil || seconds <= 0 || seconds > maxDedicatedSeconds ||
		json.Unmarshal(f["quarantineSeconds"], &quarantine) != nil || quarantine <= 0 || quarantine > maxDedicatedSeconds {
		return productAccessChange{}, false
	}
	d.node, ok = productAccessID(node)
	d.ttl = time.Duration(seconds) * time.Second
	d.quarantine = time.Duration(quarantine) * time.Second
	return c, ok && node == d.node.String()
}

func dedicatedAssignmentOperation(id, method, path string) huma.Operation {
	op := huma.Operation{OperationID: id, Method: method, Path: path, Tags: []string{"product-access"},
		Security:    []map[string][]string{{"OperatorCookie": {}}},
		Summary:     "Read the dedicated node reservation of a user assignment",
		Description: "Administrator session only. A reserved node does not authorize traffic.",
		Responses: map[string]*huma.Response{
			"400": dedicatedPreviewError("Invalid assignment or request", "INVALID_PRODUCT_ACCESS"),
			"401": dedicatedPreviewError("Session required"),
			"403": dedicatedPreviewError("Administrator cookie session and same origin required"),
			"404": dedicatedPreviewError("Unknown assignment", "NOT_FOUND"),
			"409": dedicatedPreviewError("Assignment, product, source or node unavailable", "PRODUCT_ACCESS_CHANGED"),
			"429": dedicatedRateLimitError(),
			"500": dedicatedPreviewError("Unable to access the dedicated reservation", "INTERNAL_ERROR"),
			"503": dedicatedPreviewError("Session check unavailable"),
		}}
	if method == http.MethodPut {
		op.Summary = "Reserve an exclusive exit or begin its withdrawal"
		op.Description = "Administrator session and matching Origin required. Reserving narrows the current grant immediately. Withdrawal requires the exact assignment and lease versions returned by GET. It retains the address claim until cleanup and quarantine are complete."
		op.MaxBodyBytes = httpjson.BodyLimit
		op.Responses["415"] = dedicatedPreviewError("JSON required", "JSON_REQUIRED")
	}
	return op
}

func registerDedicatedAssignments(api, admin huma.API, p Parts, pool *pgxpool.Pool, writers *operatorWriters, clock kernel.Clock) {
	const path = "/api/product-access/assignments/{id}/dedicated-node"
	type read struct {
		ID string `path:"id"`
	}
	type reply struct{ Body dedicatedAssignmentView }
	huma.Register(admin, dedicatedAssignmentOperation("getDedicatedAssignment", http.MethodGet, path), func(ctx context.Context, in *read) (*reply, error) {
		id, ok := productAccessID(in.ID)
		if !ok || id.String() != in.ID {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out reply
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			policy, err := productaccess.Load(ctx, tx)
			if err != nil {
				return fmt.Errorf("load dedicated policy: %w", err)
			}
			a, err := dedicatedUserAssignment(policy, id)
			if err != nil {
				return err
			}
			out.Body = dedicatedAssignmentView{Version: a.Version, Status: "unassigned"}
			if a.LeaseID != uuid.Nil {
				state, leaseVersion, err := exitrights.DedicatedAssignmentState(ctx, tx, dedicatedOwner(a), a.LeaseID)
				if err != nil {
					return dedicatedFailure(err)
				}
				if state == "" || leaseVersion < a.LeaseVersion || leaseVersion > maxDedicatedVersion {
					return productaccess.ErrConflict
				}
				out.Body.Status, out.Body.LeaseVersion = string(state), leaseVersion
			}
			return nil
		})
		if err != nil {
			return nil, productAccessError(err)
		}
		return &out, nil
	})
	type dedicatedAssignmentResult struct {
		Version int64  `json:"version"`
		Status  string `json:"status" enum:"reserved,withdrawing"`
	}
	type writeReply struct{ Body dedicatedAssignmentResult }
	huma.Register(admin, dedicatedAssignmentOperation("putDedicatedAssignment", http.MethodPut, path), func(ctx context.Context, in *productAccessInput) (*writeReply, error) {
		change, ok := parseDedicatedAssignment(in)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		version, err := writeProductAccess(ctx, pool, p, writers, clock, change)
		if err != nil {
			return nil, productAccessError(dedicatedFailure(err))
		}
		status := "reserved"
		if change.dedicated.revoke {
			status = "withdrawing"
		}
		return &writeReply{Body: dedicatedAssignmentResult{Version: version, Status: status}}, nil
	})
	op := api.OpenAPI().Paths[path]
	op.Put = documentNodeWrite(op.Put, dedicatedAssignmentBody())
}

func dedicatedAssignmentBody() *huma.RequestBody {
	number := func(maximum int64) *huma.Schema {
		return &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maximum))}
	}
	shape := func(action string) *huma.Schema {
		obj := &huma.Schema{Type: "object", AdditionalProperties: false, Required: []string{"action", "expectedVersion"}, Properties: map[string]*huma.Schema{
			"action": {Type: "string", Enum: []any{action}}, "expectedVersion": number(maxDedicatedVersion - 1),
		}}
		if action == "reserve" {
			obj.Required = append(obj.Required, "nodeId", "expectedProductVersion", "ttlSeconds", "quarantineSeconds")
			obj.Properties["nodeId"] = &huma.Schema{Type: "string", Format: "uuid"}
			obj.Properties["expectedProductVersion"] = number(maxDedicatedVersion)
			obj.Properties["ttlSeconds"] = number(maxDedicatedSeconds)
			obj.Properties["quarantineSeconds"] = number(maxDedicatedSeconds)
		} else {
			obj.Required = append(obj.Required, "expectedLeaseVersion")
			obj.Properties["expectedLeaseVersion"] = number(maxDedicatedVersion - 1)
		}
		return obj
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{shape("reserve"), shape("revoke")}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
