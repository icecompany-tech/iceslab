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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/ipchecks"
)

const ipCheckPath = "/api/nodes/{id}/addresses/{addressId}/checks/{check}"

type IPCheckTarget struct {
	Node    string `path:"id"`
	Address string `path:"addressId"`
	Check   string `path:"check"`
}
type ipCheckWrite struct {
	IPCheckTarget
	RawBody []byte
}

type ipCheckLastRun struct {
	Status     string    `json:"status" enum:"pass,fail,unknown,stale"`
	ObservedAt time.Time `json:"observedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	DurationMS int64     `json:"durationMs" minimum:"0"`
}

type ipCheckVersion struct {
	LastRun    *ipCheckLastRun `json:"lastRun,omitempty"`
	Version    int64           `json:"version"`
	TimeoutMS  int64           `json:"timeoutMs"`
	TTLSeconds int64           `json:"ttlSeconds"`
	Country    string          `json:"country,omitempty"`
}

type ipCheckHistory struct {
	Check    string           `json:"check"`
	Mode     string           `json:"mode" enum:"observe"`
	Versions []ipCheckVersion `json:"versions" nullable:"false"`
}
type ipCheckReply struct{ Body ipCheckHistory }

type ipCheckChange struct {
	expected                          int64
	generation, revision, expectation string
	timeoutMS, ttlSeconds             int64
	country                           string
}

func parseIPCheck(check string, raw []byte) (ipCheckChange, bool) {
	var c ipCheckChange
	size := 6
	if check == "e4.country.v1" {
		size++
	}
	fields, ok := strictOperatorFields(raw, size)
	if !ok || len(fields) != size || json.Unmarshal(fields["expectedVersion"], &c.expected) != nil || c.expected < 0 || c.expected >= 1<<53-1 ||
		json.Unmarshal(fields["generation"], &c.generation) != nil || c.generation == "" ||
		json.Unmarshal(fields["revision"], &c.revision) != nil || c.revision == "" ||
		json.Unmarshal(fields["expectationVersion"], &c.expectation) != nil || c.expectation == "" ||
		json.Unmarshal(fields["timeoutMs"], &c.timeoutMS) != nil || c.timeoutMS < 1000 || c.timeoutMS > 30000 ||
		json.Unmarshal(fields["ttlSeconds"], &c.ttlSeconds) != nil || c.ttlSeconds < 60 || c.ttlSeconds > 86400 {
		return c, false
	}
	if check == "e4.country.v1" {
		if json.Unmarshal(fields["country"], &c.country) != nil || len(c.country) != 2 {
			return c, false
		}
		for _, b := range c.country {
			if b < 'A' || b > 'Z' {
				return c, false
			}
		}
	}
	return c, true
}

// Only a template and bounded scalar settings come from the operator.
// The source, expected public address and target identity come from the
// locked inventory. No endpoint accepts code, results or an observer claim.
func (target IPCheckTarget) definition(inv addressinventory.Inventory, c ipCheckChange) (ipchecks.VersionedDefinition, error) {
	if inv.NodeID != target.Node || inv.Status != "ready" || c.generation != inv.Generation || c.revision != inv.Revision || c.expectation != inv.ExpectationVersion {
		return ipchecks.VersionedDefinition{}, ipchecks.ErrVersionConflict
	}
	for _, a := range inv.Addresses {
		if a.ID != target.Address {
			continue
		}
		if !a.Up || a.State != "confirmed" || a.PublicIP == "" {
			return ipchecks.VersionedDefinition{}, ipchecks.ErrVersionConflict
		}
		params := []ipchecks.Parameter{}
		if c.country != "" {
			params = append(params, ipchecks.Parameter{Name: "expectedCountry", Kind: ipchecks.ParameterString, String: c.country})
		}
		d := ipchecks.Definition{Schema: 1, Check: target.Check, NodeID: target.Node, AddressID: a.ID, Version: c.expected + 1, Mode: "egress",
			SourceIP: a.LocalIP, ExpectedPublicIP: a.PublicIP, Timeout: time.Duration(c.timeoutMS) * time.Millisecond, TTL: time.Duration(c.ttlSeconds) * time.Second,
			RouteID: "observe:" + a.ID, DNSRouteID: "observe-dns:" + a.ID, Params: params}
		def, err := ipchecks.NewVersionedDefinition(d)
		if err != nil {
			return ipchecks.VersionedDefinition{}, fmt.Errorf("prepare observation: %w", err)
		}
		return def, nil
	}
	return ipchecks.VersionedDefinition{}, ipchecks.ErrNotFound
}

func (target IPCheckTarget) save(ctx context.Context, tx pgx.Tx, node uuid.UUID, inv addressinventory.Inventory, c ipCheckChange, p Parts, clock kernel.Clock) error {
	def, err := target.definition(inv, c)
	if err != nil {
		return err
	}
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return err
	}
	if err = ipchecks.NewStore(nil, 0).PutDefinition(ctx, tx, def, c.expected); err != nil {
		return fmt.Errorf("save observation: %w", err)
	}
	detail, err := json.Marshal(map[string]any{"check": def.Check, "version": def.Version, "mode": "observe"})
	if err != nil {
		return fmt.Errorf("encode observation event: %w", err)
	}
	if err := journal.NewWriter(tx, nil, clock, p.Logger).Record(ctx, journal.Entry{
		Detail: detail, Actor: actor, Action: "node.ipCheck.version", Outcome: "ok",
		Target: journal.Party{Kind: "node", ID: &node, Label: "address " + target.Address},
	}); err != nil {
		return fmt.Errorf("audit observation: %w", err)
	}
	return nil
}

func registerIPChecks(api huma.API, p Parts, pool *pgxpool.Pool, origin string, clock kernel.Clock) {
	private := huma.NewGroup(api)
	private.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		ctx.SetHeader("Cache-Control", "private, no-store")
		next(ctx)
	})
	admin := authenticatedGroup(private, p.Auth, nil, coreReleaseAdmin)
	admin.UseMiddleware(productAccessGuard(origin))
	run := func(ctx context.Context, target IPCheckTarget, change *ipCheckChange) (*ipCheckReply, error) {
		node, nOK := sharedAuthorityUUID(target.Node)
		_, aOK := sharedAuthorityUUID(target.Address)
		if !nOK || !aOK || (target.Check != "e4.country.v1" && target.Check != "e4.nat_ip.v1" && target.Check != "e4.gemini.v1") {
			return nil, invalidIPCheck()
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out := ipCheckHistory{Check: target.Check, Mode: "observe", Versions: []ipCheckVersion{}}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			inv, found, err := addressinventory.ReadLocked(ctx, tx, node)
			if err != nil {
				return fmt.Errorf("lock observation target: %w", err)
			}
			if !found {
				return ipchecks.ErrNotFound
			}
			if change != nil {
				if err := target.save(ctx, tx, node, inv, *change, p, clock); err != nil {
					return err
				}
			}
			versions, err := ipchecks.ListDefinitions(ctx, tx, target.Node, target.Address, target.Check)
			if err != nil {
				return fmt.Errorf("read observation history: %w", err)
			}
			if len(versions) == 0 {
				present := false
				for _, a := range inv.Addresses {
					if a.ID == target.Address {
						present = true
						break
					}
				}
				if !present {
					return ipchecks.ErrNotFound
				}
			}
			runs, err := ipchecks.LastObservedRuns(ctx, tx, target.Node, target.Address, target.Check)
			if err != nil {
				return fmt.Errorf("read observation results: %w", err)
			}
			now := clock.Now()
			for _, d := range versions {
				item := ipCheckVersion{Version: d.Version, TimeoutMS: d.Timeout.Milliseconds(), TTLSeconds: int64(d.TTL / time.Second)}
				if last, ok := runs[d.Ref()]; ok {
					if !now.Before(last.ExpiresAt) {
						last.Status = ipchecks.StatusStale
					}
					item.LastRun = &ipCheckLastRun{Status: string(last.Status), ObservedAt: last.ObservedAt, ExpiresAt: last.ExpiresAt, DurationMS: last.Duration.Milliseconds()}
				}
				for _, param := range d.Params {
					if param.Name == "expectedCountry" && param.Kind == ipchecks.ParameterString {
						item.Country = param.String
					}
				}
				out.Versions = append(out.Versions, item)
			}
			return nil
		})
		switch {
		case err == nil:
			return &ipCheckReply{Body: out}, nil
		case errors.Is(err, ipchecks.ErrNotFound):
			return nil, createAnswer(404, "IP_CHECK_ADDRESS_NOT_FOUND", "Address not found")
		case errors.Is(err, ipchecks.ErrVersionConflict):
			return nil, createAnswer(409, "IP_CHECK_CHANGED", "Refresh the inventory and check history")
		default:
			return nil, createAnswer(500, "INTERNAL_ERROR", "Internal server error")
		}
	}
	huma.Register(admin, huma.Operation{OperationID: "getIPCheckVersions", Method: http.MethodGet, Path: ipCheckPath, Tags: []string{"nodes"}, Summary: "List the last 20 observation definitions", Errors: []int{400, 401, 403, 404, 500}}, func(ctx context.Context, in *IPCheckTarget) (*ipCheckReply, error) { return run(ctx, *in, nil) })
	huma.Register(admin, huma.Operation{OperationID: "putIPCheckVersion", Method: http.MethodPut, Path: ipCheckPath, Tags: []string{"nodes"}, Summary: "Save an observation definition without running a check or granting access", MaxBodyBytes: 4096, Errors: []int{400, 401, 403, 404, 409, 413, 415, 500}}, func(ctx context.Context, in *ipCheckWrite) (*ipCheckReply, error) {
		c, ok := parseIPCheck(in.Check, in.RawBody)
		if !ok {
			return nil, invalidIPCheck()
		}
		return run(ctx, in.IPCheckTarget, &c)
	})
	path := api.OpenAPI().Paths[ipCheckPath]
	path.Put = documentNodeWrite(path.Put, ipCheckSchema())
}

func invalidIPCheck() *httpjson.Answer {
	return createAnswer(http.StatusBadRequest, "INVALID_IP_CHECK", "Invalid observation definition")
}

func ipCheckSchema() *huma.RequestBody {
	obj := &huma.Schema{Type: "object", AdditionalProperties: false, Required: []string{"expectedVersion", "generation", "revision", "expectationVersion", "timeoutMs", "ttlSeconds"}, Properties: map[string]*huma.Schema{
		"expectedVersion": {Type: "integer", Format: "int64", Minimum: new(0.0), Maximum: new(9007199254740990.0)},
		"generation":      {Type: "string", Format: "uuid"}, "revision": {Type: "string"}, "expectationVersion": {Type: "string"},
		"timeoutMs": {Type: "integer", Minimum: new(1000.0), Maximum: new(30000.0)}, "ttlSeconds": {Type: "integer", Minimum: new(60.0), Maximum: new(86400.0)},
		"country": {Type: "string", Pattern: "^[A-Z]{2}$", Description: "Required only for e4.country.v1. Omit for other templates."},
	}}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: obj}}}
}
