package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// The decision authorizes one direction. It conveys neither agent readiness
// nor evidence that the tunnel can carry traffic.
type nativePairView struct {
	Version int64  `json:"version"`
	Status  string `json:"status" enum:"unassigned,approved,revoked"`
}
type nativePairChange struct {
	rotate   bool
	pair     wire.NativeGREPair
	expected int64
}

func parseNativePair(in *productAccessInput) (nativePairChange, bool) {
	var c nativePairChange
	id, ok := awgGrantID(in.ID)
	if !ok {
		return c, false
	}
	c.pair.ID = id
	f, ok := strictOperatorFields(in.RawBody, 6)
	var action string
	if !ok || json.Unmarshal(f["action"], &action) != nil || json.Unmarshal(f["expectedVersion"], &c.expected) != nil || c.expected < 0 || c.expected >= maxAWGGrantNumber {
		return c, false
	}
	if action == "revoke" {
		return c, len(f) == 2 && c.expected > 0
	}
	c.rotate = action == "rotate"
	if (!c.rotate && action != "approve") || (c.rotate && c.expected == 0) || len(f) != 6 {
		return c, false
	}
	c.pair.Approved = !c.rotate
	for name, end := range map[string]*wire.NativeGREPairSide{"entry": &c.pair.Entry, "exit": &c.pair.Exit} {
		var node, outer string
		if json.Unmarshal(f[name+"NodeId"], &node) != nil || json.Unmarshal(f[name+"Outer"], &outer) != nil {
			return c, false
		}
		if end.NodeID, ok = awgGrantID(node); !ok {
			return c, false
		}
		ip, err := netip.ParseAddr(outer)
		if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.String() != outer {
			return c, false
		}
		end.Outer = ip
	}
	return c, c.pair.Entry.NodeID != c.pair.Exit.NodeID && c.pair.Entry.Outer != c.pair.Exit.Outer
}

func nativePairState(v int64, approved bool) nativePairView {
	status := "revoked"
	if v == 0 {
		status = "unassigned"
	} else if approved {
		status = "approved"
	}
	return nativePairView{Version: v, Status: status}
}

func registerNativeGREPairs(api, admin huma.API, p Parts, pool *pgxpool.Pool, clock kernel.Clock) {
	const path = "/api/product-access/native-gre-pairs/{id}"
	type read struct {
		ID string `path:"id"`
	}
	type reply struct{ Body nativePairView }
	huma.Register(admin, huma.Operation{OperationID: "getNativeGREPair", Method: http.MethodGet, Path: path, Tags: []string{"product-access"}}, func(ctx context.Context, in *read) (*reply, error) {
		id, ok := awgGrantID(in.ID)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out reply
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			pair, v, err := nativegre.ReadPairApproval(ctx, tx, id)
			if err != nil {
				return fmt.Errorf("load native GRE decision: %w", err)
			}
			out.Body = nativePairState(v, pair.Approved)
			return nil
		})
		if err != nil {
			return nil, productAccessError(err)
		}
		return &out, nil
	})
	huma.Register(admin, huma.Operation{OperationID: "putNativeGREPair", Method: http.MethodPut, Path: path, Tags: []string{"product-access"}, MaxBodyBytes: httpjson.BodyLimit}, func(ctx context.Context, in *productAccessInput) (*reply, error) {
		c, ok := parseNativePair(in)
		if !ok {
			return nil, productAccessError(productaccess.ErrInvalid)
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := writeNativePair(ctx, pool, p, clock, c); err != nil {
			return nil, productAccessError(err)
		}
		return &reply{Body: nativePairState(c.expected+1, c.pair.Approved)}, nil
	})
	op := api.OpenAPI().Paths[path]
	op.Put = documentNodeWrite(op.Put, nativePairSchema())
}

func writeNativePair(ctx context.Context, pool *pgxpool.Pool, p Parts, clock kernel.Clock, c nativePairChange) error {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		label := "Native GRE pair revoked"
		if c.pair.Approved || c.rotate {
			label = "Native GRE pair approved"
			if c.rotate {
				label = "Native GRE pair addresses rotated"
			}
			nodes := fleet.NewNodes(tx)
			for _, id := range []uuid.UUID{c.pair.Entry.NodeID, c.pair.Exit.NodeID} {
				_, live, err := nodes.Live(ctx, id)
				if err != nil {
					return fmt.Errorf("load native GRE endpoint: %w", err)
				}
				if !live {
					return productaccess.ErrConflict
				}
			}
		}
		decide := nativegre.DecidePair
		if c.rotate {
			decide = nativegre.RotatePair
		}
		if err := decide(ctx, tx, c.pair, c.expected); err != nil {
			return fmt.Errorf("change native GRE approval: %w", err)
		}
		return journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{Action: "settings.update", Actor: actor, Outcome: "ok",
			Detail: json.RawMessage(`{"changed":["productAccess.nativeGREPair"]}`), Target: journal.Party{Kind: "settings", ID: &c.pair.ID, Label: label}})
	})
	if errors.Is(err, nativegre.ErrStaleRevision) {
		return productaccess.ErrConflict
	}
	if err != nil {
		return fmt.Errorf("commit native GRE approval: %w", err)
	}
	return nil
}

func nativePairSchema() *huma.RequestBody {
	shape := func(action string) *huma.Schema {
		expected := &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxAWGGrantNumber - 1))}
		obj := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{"action": {Type: "string", Enum: []any{action}}, "expectedVersion": expected}, Required: []string{"action", "expectedVersion"}}
		if action != "revoke" {
			if action == "approve" {
				expected.Minimum = new(0.0)
			}
			for _, side := range []string{"entry", "exit"} {
				obj.Properties[side+"NodeId"] = &huma.Schema{Type: "string", Format: "uuid"}
				obj.Properties[side+"Outer"] = &huma.Schema{Type: "string", Format: "ipv4"}
				obj.Required = append(obj.Required, side+"NodeId", side+"Outer")
			}
		}
		return obj
	}
	schema := &huma.Schema{OneOf: []*huma.Schema{shape("approve"), shape("revoke"), shape("rotate")}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: schema}}}
}
