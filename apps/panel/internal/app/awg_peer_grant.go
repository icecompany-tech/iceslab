package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const maxAWGGrantNumber = 9007199254740991

// This status is the persisted admin decision only. It is not a GRE ACK.
type awgPeerGrantView struct {
	Version int64  `json:"version"`
	Status  string `json:"status" enum:"unassigned,assigned,revoked"`
}
type awgPeerGrantChange struct {
	grant    exitrights.AWGPeerGrant
	expected int64
}

func awgGrantID(raw string) (uuid.UUID, bool) {
	id, ok := productAccessID(raw)
	return id, ok && id.String() == raw
}

func parseAWGPeerGrant(in *productAccessInput) (awgPeerGrantChange, bool) {
	var c awgPeerGrantChange
	device, ok := awgGrantID(in.ID)
	if !ok {
		return c, false
	}
	f, ok := strictOperatorFields(in.RawBody, 7)
	var action, binding, lease string
	if !ok || json.Unmarshal(f["action"], &action) != nil || json.Unmarshal(f["expectedVersion"], &c.expected) != nil || c.expected < 0 || c.expected >= maxAWGGrantNumber {
		return c, false
	}
	g := &c.grant
	g.DeviceID = device
	if action == "revoke" {
		g.Revoked = true
		return c, len(f) == 2 && c.expected > 0
	}
	if action != "assign" || len(f) != 7 || json.Unmarshal(f["bindingId"], &binding) != nil || json.Unmarshal(f["leaseId"], &lease) != nil {
		return c, false
	}
	if g.BindingID, ok = awgGrantID(binding); !ok {
		return c, false
	}
	if g.LeaseID, ok = awgGrantID(lease); !ok {
		return c, false
	}
	for key, dst := range map[string]*int64{"leaseVersion": &g.LeaseVersion, "deviceRevision": &g.DeviceRevision, "deliveryRevision": &g.DeliveryRevision} {
		if json.Unmarshal(f[key], dst) != nil || *dst < 1 || *dst > maxAWGGrantNumber {
			return c, false
		}
	}
	return c, true
}

func registerAWGPeerGrants(api, admin huma.API, p Parts, pool *pgxpool.Pool, clock kernel.Clock) {
	const path = "/api/product-access/awg-devices/{id}/exit"
	type read struct {
		ID string `path:"id"`
	}
	type reply struct{ Body awgPeerGrantView }
	huma.Register(admin, huma.Operation{OperationID: "getAWGPeerGrant", Method: http.MethodGet, Path: path, Tags: []string{"product-access"}}, func(ctx context.Context, in *read) (*reply, error) {
		id, ok := awgGrantID(in.ID)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out reply
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			g, found, err := exitrights.ReadAWGPeerGrant(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("read AWG peer decision: %w", err)
			}
			out.Body.Version = g.Version
			switch {
			case !found:
				if _, err := awgdevices.ResolveDeviceTarget(ctx, tx, id); err != nil {
					return productaccess.ErrNotFound
				}
				out.Body.Status = "unassigned"
			case g.Revoked:
				out.Body.Status = "revoked"
			default:
				out.Body.Status = "assigned"
			}
			return nil
		})
		if err != nil {
			return nil, productAccessError(err)
		}
		return &out, nil
	})
	huma.Register(admin, huma.Operation{OperationID: "putAWGPeerGrant", Method: http.MethodPut, Path: path, Tags: []string{"product-access"}, MaxBodyBytes: httpjson.BodyLimit}, func(ctx context.Context, in *productAccessInput) (*reply, error) {
		change, ok := parseAWGPeerGrant(in)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := writeAWGPeerGrant(ctx, pool, p, clock, change); err != nil {
			return nil, productAccessError(err)
		}
		status := "assigned"
		if change.grant.Revoked {
			status = "revoked"
		}
		return &reply{Body: awgPeerGrantView{Version: change.expected + 1, Status: status}}, nil
	})
	op := api.OpenAPI().Paths[path]
	op.Put = documentNodeWrite(op.Put, awgGrantSchema())
}

func writeAWGPeerGrant(ctx context.Context, pool *pgxpool.Pool, p Parts, clock kernel.Clock, c awgPeerGrantChange) error {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return err
	}
	// LockAWGDeviceAccess is followed by a fresh statement snapshot. A
	// serializable snapshot acquired during discovery could predate a
	// concurrently committed membership change.
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		locked, err := productaccess.TryLock(ctx, tx)
		if err != nil {
			return fmt.Errorf("lock AWG peer decision: %w", err)
		}
		if !locked {
			return productaccess.ErrConflict
		}
		label := "AWG peer exit assigned"
		if c.grant.Revoked {
			// Revocation must work even when the entry, owner or lease has disappeared.
			label = "AWG peer exit revoked"
			if err := exitrights.SaveAWGPeerGrant(ctx, tx, c.grant, c.expected); err != nil {
				return fmt.Errorf("revoke AWG peer decision: %w", err)
			}
		} else if err := assignAWGPeerGrant(ctx, tx, c, clock.Now()); err != nil {
			return err
		}
		return journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{Action: "settings.update", Actor: actor, Outcome: "ok",
			Detail: json.RawMessage(`{"changed":["productAccess.awgPeerExit"]}`), Target: journal.Party{Kind: "settings", ID: &c.grant.DeviceID, Label: label}})
	})
	if err != nil {
		var db *pgconn.PgError
		if errors.Is(err, exitrights.ErrConflict) || errors.Is(err, exitrights.ErrNoAccess) || (errors.As(err, &db) && (db.Code == "40001" || db.Code == "40P01")) {
			return productaccess.ErrConflict
		}
		return fmt.Errorf("commit AWG peer grant: %w", err)
	}
	return nil
}

func assignAWGPeerGrant(ctx context.Context, tx pgx.Tx, c awgPeerGrantChange, now time.Time) error {
	g := c.grant
	ref, err := awgdevices.ResolveDeviceTarget(ctx, tx, g.DeviceID)
	if err != nil || ref.BindingID != g.BindingID || ref.DeliveryRevision != g.DeliveryRevision || ref.DeviceRevision != g.DeviceRevision {
		return productaccess.ErrConflict
	}
	if err := subscribers.LockAWGDeviceAccess(ctx, tx, ref.OwnerID, ref.ProfileID, ref.BindingID, ref.NodeID); err != nil {
		if errors.Is(err, subscribers.ErrAWGDeviceAccessBusy) || errors.Is(err, subscribers.ErrAWGDeviceAccessDenied) {
			return productaccess.ErrConflict
		}
		return fmt.Errorf("lock AWG entry for assignment: %w", err)
	}
	// Discovery alone cannot authorize a write. Re-read both the target
	// and the receipt while the product and membership fences are held.
	current, err := awgdevices.ResolveDeviceTarget(ctx, tx, g.DeviceID)
	if err != nil || current != ref {
		return productaccess.ErrConflict
	}
	g.OwnerID, g.ProfileID, g.EntryNodeID = ref.OwnerID, ref.ProfileID, ref.NodeID
	g.ProductID, g.ExitNodeID, err = exitrights.AWGLeaseTarget(ctx, tx, g.LeaseID, g.LeaseVersion, g.OwnerID)
	if err != nil {
		return fmt.Errorf("resolve AWG peer exit: %w", err)
	}
	link, err := peerLink(ref.Identity)
	if err != nil || g.EntryNodeID == g.ExitNodeID || nativegre.CheckAWGPair(ctx, tx, link, g.EntryNodeID, g.ExitNodeID) != nil {
		return productaccess.ErrConflict
	}
	if err := exitrights.SaveAWGPeerGrant(ctx, tx, g, c.expected); err != nil {
		return fmt.Errorf("save AWG peer decision: %w", err)
	}
	// Reuse the admission checks inside the same transaction. No side effects
	// reach a node, and any failed proof rolls back the tentative decision.
	want := AWGPeerRoute{Peer: ref, GrantVersion: c.expected + 1, LeaseID: g.LeaseID, LeaseVersion: g.LeaseVersion, ProductID: g.ProductID, ValidUntil: now}
	want.Entry.NodeID = g.EntryNodeID
	want.Exit.NodeID = g.ExitNodeID
	if err := resolveAWGSourcePolicy(ctx, tx, want, now, &wire.NativeGREPolicy{}); err != nil {
		return productaccess.ErrConflict
	}
	return nil
}

func awgGrantSchema() *huma.RequestBody {
	shape := func(action string) *huma.Schema {
		expected := &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxAWGGrantNumber - 1))}
		obj := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{"action": {Type: "string", Enum: []any{action}}, "expectedVersion": expected}, Required: []string{"action", "expectedVersion"}}
		if action == "assign" {
			expected.Minimum = new(0.0)
			for _, key := range []string{"bindingId", "leaseId"} {
				obj.Properties[key] = &huma.Schema{Type: "string", Format: "uuid"}
				obj.Required = append(obj.Required, key)
			}
			for _, key := range []string{"deviceRevision", "deliveryRevision", "leaseVersion"} {
				obj.Properties[key] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxAWGGrantNumber))}
				obj.Required = append(obj.Required, key)
			}
		}
		return obj
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{shape("assign"), shape("revoke")}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
