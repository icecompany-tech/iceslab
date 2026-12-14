package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
)

type nodeUpdatePatch struct {
	Name, Address, CountryCode, Domain         *string
	RegionID                                   *uuid.UUID
	PolicyID                                   *uuid.UUID
	MaxUsers                                   *int32
	ConsumptionMultiplier                      *float64
	Hardening, DNS                             json.RawMessage
	CoreRecipes                                json.RawMessage
	CoreVersions                               map[string]*string
	HasCountry, HasDomain                      bool
	HasRegion, HasMax, HasPolicy, HasHardening bool
	HasDNS, HasCoreRecipes, HasCoreVersions    bool
	CoreVersionsReset                          bool
}

var nodeNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)
var nodeAddressPattern = regexp.MustCompile(`^[a-zA-Z0-9.-]{1,255}$`)
var nodeCountryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
var nodeDomainPattern = regexp.MustCompile(`^[a-zA-Z0-9.-]{1,255}$`)

func validNodeAddress(s string) bool {
	if len(s) < 3 || len(s) > 255 {
		return false
	}
	host, port, hasPort := strings.Cut(s, ":")
	if !nodeAddressPattern.MatchString(host) || len(port) > 5 || strings.HasPrefix(port, "+") {
		return false
	}
	if !hasPort {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func parseNodeUpdate(raw []byte) (nodeUpdatePatch, error) {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nodeUpdatePatch{}, fmt.Errorf("object required")
	}
	var out nodeUpdatePatch
	decode := func(key string, dst any) error {
		v, ok := values[key]
		if !ok {
			return nil
		}
		if string(v) == "null" {
			return nil
		}
		return json.Unmarshal(v, dst)
	}
	decodeRequired := func(key string, dst any) error {
		v, ok := values[key]
		if !ok {
			return nil
		}
		if string(v) == "null" {
			return fmt.Errorf("%s cannot be null", key)
		}
		return json.Unmarshal(v, dst)
	}
	if err := decodeRequired("name", &out.Name); err != nil {
		return out, fmt.Errorf("name must be a string")
	}
	if err := decodeRequired("address", &out.Address); err != nil {
		return out, fmt.Errorf("address must be a string")
	}
	if out.Name != nil && !nodeNamePattern.MatchString(*out.Name) {
		return out, fmt.Errorf("name is invalid")
	}
	if out.Address != nil && !validNodeAddress(*out.Address) {
		return out, fmt.Errorf("address is invalid")
	}
	if err := decode("countryCode", &out.CountryCode); err != nil {
		return out, fmt.Errorf("countryCode must be a string")
	}
	if _, ok := values["countryCode"]; ok {
		out.HasCountry = true
		if out.CountryCode != nil && !nodeCountryPattern.MatchString(*out.CountryCode) {
			return out, fmt.Errorf("countryCode is invalid")
		}
	}
	if err := decode("domain", &out.Domain); err != nil {
		return out, fmt.Errorf("domain must be a string")
	}
	if _, ok := values["domain"]; ok {
		out.HasDomain = true
		if out.Domain != nil && !nodeDomainPattern.MatchString(*out.Domain) {
			return out, fmt.Errorf("domain is invalid")
		}
	}
	if v, ok := values["regionId"]; ok {
		out.HasRegion = true
		if string(v) != "null" {
			var s string
			if json.Unmarshal(v, &s) != nil {
				return out, fmt.Errorf("regionId must be a UUID")
			}
			id, e := uuid.Parse(s)
			if e != nil {
				return out, fmt.Errorf("regionId must be a UUID")
			}
			out.RegionID = &id
		}
	}
	if v, ok := values["policyId"]; ok {
		out.HasPolicy = true
		if string(v) != "null" {
			var s string
			if json.Unmarshal(v, &s) != nil {
				return out, fmt.Errorf("policyId must be a UUID")
			}
			id, e := uuid.Parse(s)
			if e != nil {
				return out, fmt.Errorf("policyId must be a UUID")
			}
			out.PolicyID = &id
		}
	}
	if v, ok := values["maxUsers"]; ok {
		out.HasMax = true
		if string(v) != "null" {
			var weight float64
			if json.Unmarshal(v, &weight) != nil || weight < 1 || weight > nodeinput.MaxUsersLimit || math.Trunc(weight) != weight {
				return out, fmt.Errorf("maxUsers must be an integer between 1 and %d", nodeinput.MaxUsersLimit)
			}
			out.MaxUsers = new(int32(weight))
		}
	}
	if v, ok := values["consumptionMultiplier"]; ok {
		var x float64
		if string(v) == "null" || json.Unmarshal(v, &x) != nil || math.IsNaN(x) || math.IsInf(x, 0) || x < 0 || x > 100 || math.Abs(x*10-math.Round(x*10)) > 1e-9 {
			return out, fmt.Errorf("consumptionMultiplier must be a tenth between 0 and 100")
		}
		out.ConsumptionMultiplier = &x
	}
	if v, ok := values["hardening"]; ok {
		out.HasHardening = true
		out.Hardening = v
		if err := validateNodeHardening(v); err != nil {
			return out, err
		}
	}
	if v, ok := values["dns"]; ok {
		dns, err := nodeinput.ParseDNS(v)
		if err != nil {
			return out, fmt.Errorf("invalid dns: %w", err)
		}
		out.DNS, err = json.Marshal(dns)
		if err != nil {
			return out, fmt.Errorf("encode dns: %w", err)
		}
		out.HasDNS = true
	}
	if v, ok := values["coreRecipes"]; ok {
		out.HasCoreRecipes = true
		var recipes map[string]json.RawMessage
		if string(v) == "null" || json.Unmarshal(v, &recipes) != nil {
			return out, fmt.Errorf("coreRecipes must be an object")
		}
		for engine, recipe := range recipes {
			if string(recipe) == "null" {
				continue
			}
			if _, err := corereleases.ResolveRecipeInstall(engine, recipe); err != nil {
				return out, fmt.Errorf("coreRecipes.%s is invalid", engine)
			}
		}
		out.CoreRecipes = v
	}
	if v, ok := values["coreVersions"]; ok {
		out.HasCoreVersions = true
		if string(v) == "null" {
			out.CoreVersionsReset = true
		} else {
			if json.Unmarshal(v, &out.CoreVersions) != nil || out.CoreVersions == nil {
				return out, fmt.Errorf("coreVersions must be an object")
			}
			for component, version := range out.CoreVersions {
				if !slices.Contains(strings.Fields(nodeinput.Components), component) || (version != nil && !nodeinput.ValidVersion(*version)) {
					return out, fmt.Errorf("coreVersions.%s is invalid", component)
				}
			}
		}
	}
	return out, nil
}

func validateNodeHardening(raw json.RawMessage) error {
	if string(raw) == "null" {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return errors.New("hardening must be an object or null")
	}
	for key, value := range obj {
		switch key {
		case "ufwLockdown", "fail2ban", "realisticFallback":
			var b bool
			if string(value) == "null" || json.Unmarshal(value, &b) != nil {
				return fmt.Errorf("hardening.%s must be boolean", key)
			}
		case "sshAllowlist":
			var rawList []json.RawMessage
			if string(value) == "null" || json.Unmarshal(value, &rawList) != nil || len(rawList) > 16 {
				return errors.New("hardening.sshAllowlist is invalid")
			}
			for _, rawEntry := range rawList {
				var entry string
				if string(rawEntry) == "null" || json.Unmarshal(rawEntry, &entry) != nil {
					return errors.New("hardening.sshAllowlist contains an invalid address")
				}
				if ip := net.ParseIP(entry); ip == nil {
					if _, _, err := net.ParseCIDR(entry); err != nil {
						return errors.New("hardening.sshAllowlist contains an invalid address")
					}
				}
			}
		default:
			return fmt.Errorf("hardening.%s is not allowed", key)
		}
	}
	return nil
}

type nodeUpdateWriter struct {
	pool  *pgxpool.Pool
	queue interface {
		EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
	}
}

func nodeSecretPatchAllowed(ctx context.Context) bool {
	principal, ok := kernel.ActingPrincipal(ctx)
	return ok && principal.Token == nil && principal.Role == "admin"
}

func (w nodeUpdateWriter) Update(ctx context.Context, id uuid.UUID, p nodeUpdatePatch) error {
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Policy writers lock policy then assigned nodes. Take the same first
		// lock here, before the node row, so an attach cannot deadlock a rule edit.
		if p.HasPolicy && p.PolicyID != nil {
			if err := nodepolicies.LockPolicyForAttach(ctx, tx, *p.PolicyID); err != nil {
				return fmt.Errorf("lock node policy for attach: %w", err)
			}
		}
		current, err := fleet.LockNodeEdit(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("lock node for update: %w", err)
		}
		if p.Name != nil && *p.Name != current.Name {
			exists, err := fleet.OtherNodeName(ctx, tx, id, *p.Name)
			if err != nil {
				return fmt.Errorf("check node name: %w", err)
			}
			if exists {
				return kernel.Refuse("CONFLICT", "node name already exists")
			}
		}
		if p.Address != nil && *p.Address != current.Address {
			exists, err := fleet.OtherNodeAddress(ctx, tx, id, *p.Address)
			if err != nil {
				return fmt.Errorf("check node address: %w", err)
			}
			if exists {
				return kernel.Refuse("CONFLICT", "node address already exists")
			}
		}
		configChanged := p.HasPolicy || p.HasHardening || p.HasDNS || p.HasCoreRecipes || p.HasCoreVersions
		edit := fleet.NodeEdit{
			Name: p.Name, Address: p.Address, CountryCode: p.CountryCode, Domain: p.Domain,
			HasCountry: p.HasCountry, HasDomain: p.HasDomain, HasRegion: p.HasRegion, HasMax: p.HasMax,
			RegionID: p.RegionID, MaxUsers: p.MaxUsers,
			HasHardening: p.HasHardening, HasDNS: p.HasDNS,
			LinkChanged: p.Address != nil || p.HasDomain || configChanged,
		}
		if p.HasPolicy && p.PolicyID != nil {
			bad, err := nodepolicies.PolicyFitForNode(ctx, tx, *p.PolicyID, id)
			if err != nil {
				return fmt.Errorf("check node policy fit: %w", err)
			}
			if bad != nil {
				reason := "it has a rule routing into WARP, and WARP egress is not enabled on this node"
				if bad.ActionKind == "cascade" {
					reason = "it has a rule going out through a cascade direction this node does not dial"
					if bad.LegCount > 1 {
						reason = fmt.Sprintf("it has a rule going out through a cascade direction this node reaches by %d links; a policy rule names one outbound, so pooled directions are not supported yet", bad.LegCount)
					}
				}
				return kernel.Refuse("POLICY_DOES_NOT_FIT_NODE", fmt.Sprintf("Node %q cannot run this policy: %s", current.Name, reason))
			}
		}
		if p.ConsumptionMultiplier != nil {
			v := int32(math.Round(*p.ConsumptionMultiplier * 10))
			edit.Multiplier = &v
		}
		if string(p.Hardening) != "null" {
			edit.Hardening = p.Hardening
		}
		if string(p.DNS) != "null" {
			edit.DNS = p.DNS
		}
		if p.HasCoreRecipes {
			next, err := patchNodeRecipes(current.CoreRecipes, p.CoreRecipes)
			if err != nil {
				return kernel.Refuse("VALIDATION_ERROR", err.Error())
			}
			edit.CoreRecipes = next
		}
		if p.HasCoreVersions {
			next, err := nodecreate.ResolveCoreVersionPatch(ctx, tx, current.CoreVersions, current.IntendedEngines, p.CoreVersions, p.CoreVersionsReset)
			if err != nil {
				return kernel.Refuse("VALIDATION_ERROR", err.Error())
			}
			edit.CoreVersions = next
		}
		if err := fleet.SaveNodeEdit(ctx, tx, id, edit); err != nil {
			return fmt.Errorf("save node changes: %w", err)
		}
		if p.HasPolicy {
			if err := topology.AssignNodePolicy(ctx, tx, id, p.PolicyID); err != nil {
				return fmt.Errorf("save node policy: %w", err)
			}
		}
		if configChanged {
			if err := provisioning.RecordNodeEdit(ctx, tx, id); err != nil {
				return fmt.Errorf("advance node revision: %w", err)
			}
		}
		if edit.LinkChanged {
			if err := w.queue.EnqueueInboundSync(ctx, tx, id); err != nil {
				return fmt.Errorf("queue node configuration: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("update node transaction: %w", err)
	}
	return nil
}

func patchNodeRecipes(current, patch json.RawMessage) ([]byte, error) {
	type record struct {
		Revision int             `json:"revision"`
		Recipe   json.RawMessage `json:"recipe"`
	}
	stored := map[string]record{}
	if len(current) > 0 && string(current) != "null" {
		if err := json.Unmarshal(current, &stored); err != nil {
			return nil, errors.New("stored coreRecipes are invalid")
		}
	}
	if len(patch) == 0 || string(patch) == "null" {
		return nil, errors.New("coreRecipes must be an object")
	}
	var changes map[string]json.RawMessage
	if err := json.Unmarshal(patch, &changes); err != nil {
		return nil, errors.New("coreRecipes must be an object")
	}
	for engine, recipe := range changes {
		if engine != "naive" && engine != "amneziawg" && engine != "tproxy-server" {
			return nil, fmt.Errorf("unknown recipe %q", engine)
		}
		row := stored[engine]
		row.Revision++
		if string(recipe) == "null" {
			row.Recipe = nil
		} else {
			if _, err := corereleases.ResolveRecipeInstall(engine, recipe); err != nil {
				return nil, fmt.Errorf("coreRecipes.%s is invalid", engine)
			}
			row.Recipe = append(json.RawMessage(nil), recipe...)
		}
		stored[engine] = row
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return data, fmt.Errorf("encode core recipes: %w", err)
	}
	return data, nil
}

func registerUpdateNode(api huma.API, w nodeUpdateWriter, fleetNodes *fleet.Nodes) {
	type pathInput struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "updateNode", Method: http.MethodPut, Path: "/api/nodes/{id}", Tags: []string{"nodes"}}, func(ctx context.Context, in *pathInput) (*struct{ Body nodes.PublicNode }, error) {
		id, e := uuid.Parse(in.ID)
		if e != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		raw, _ := httpjson.ParsedJSON(ctx)
		p, e := parseNodeUpdate(raw)
		if e != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", e.Error()))
		}
		if p.HasCoreRecipes {
			if !nodeSecretPatchAllowed(ctx) {
				return nil, httpjson.Refused(403, kernel.Refuse("ADMIN_SESSION_REQUIRED", ""))
			}
		}
		if e = w.Update(ctx, id, p); errors.Is(e, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		} else if e != nil {
			var refusal *kernel.Refusal
			if errors.As(e, &refusal) {
				status := http.StatusConflict
				if refusal.Code == "NOT_FOUND" {
					status = http.StatusNotFound
				}
				return nil, httpjson.Refused(status, refusal)
			}
			return nil, e
		}
		row, ok, e := fleetNodes.Live(ctx, id)
		if e != nil {
			return nil, fmt.Errorf("read live node: %w", e)
		}
		if !ok {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		return &struct{ Body nodes.PublicNode }{Body: nodes.CreatedNode(row)}, nil
	})
	path := api.OpenAPI().Paths["/api/nodes/{id}"]
	path.Put = documentNodeWrite(path.Put, nodeWriteBody(false))
}

func validateNodeDNS(raw []byte) error {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil || len(body) != 1 {
		return errors.New("body must contain only dns")
	}
	d, ok := body["dns"]
	if !ok {
		return errors.New("dns is required")
	}
	if string(d) == "null" {
		return nil
	}
	var dns struct {
		Servers []struct {
			Address      string   `json:"address"`
			Domains      []string `json:"domains"`
			ExpectIPs    []string `json:"expectIps"`
			SkipFallback bool     `json:"skipFallback"`
		} `json:"servers"`
		QueryStrategy *string `json:"queryStrategy"`
		DisableCache  *bool   `json:"disableCache"`
	}
	var dnsObject map[string]json.RawMessage
	if err := json.Unmarshal(d, &dnsObject); err != nil || dnsObject == nil {
		return errors.New("dns must be an object or null")
	}
	for key := range dnsObject {
		if key != "servers" && key != "queryStrategy" && key != "disableCache" {
			return fmt.Errorf("dns.%s is not allowed", key)
		}
	}
	var rawServers []json.RawMessage
	if v, ok := dnsObject["servers"]; !ok || json.Unmarshal(v, &rawServers) != nil {
		return errors.New("dns.servers is required")
	}
	if err := json.Unmarshal(d, &dns); err != nil || len(dns.Servers) < 1 || len(dns.Servers) > 16 {
		return errors.New("dns.servers must contain 1..16 entries")
	}
	seen := map[string]bool{}
	for i, s := range dns.Servers {
		var serverObject map[string]json.RawMessage
		_ = json.Unmarshal(rawServers[i], &serverObject)
		for key := range serverObject {
			if key != "address" && key != "domains" && key != "expectIps" && key != "skipFallback" {
				return fmt.Errorf("dns.servers[%d].%s is not allowed", i, key)
			}
		}
		if len(s.Address) < 1 || len(s.Address) > 253 || seen[s.Address] {
			return fmt.Errorf("dns.servers[%d].address is invalid or duplicated", i)
		}
		seen[s.Address] = true
		if ip := net.ParseIP(s.Address); ip == nil {
			u, err := url.Parse(s.Address)
			if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Fragment != "" || u.Port() == "0" {
				return fmt.Errorf("dns.servers[%d].address must be an IP or HTTPS resolver", i)
			}
		}
		if len(s.Domains) > 64 || len(s.ExpectIPs) > 32 {
			return fmt.Errorf("dns.servers[%d] has too many matchers", i)
		}
		for j, d := range s.Domains {
			if len(d) == 0 || len(d) > 253 || net.ParseIP(d) != nil {
				return fmt.Errorf("dns.servers[%d].domains[%d] is invalid", i, j)
			}
		}
		for j, p := range s.ExpectIPs {
			if len(p) == 0 || len(p) > 64 {
				return fmt.Errorf("dns.servers[%d].expectIps[%d] is invalid", i, j)
			}
			if ip := net.ParseIP(p); ip == nil {
				if _, _, err := net.ParseCIDR(p); err != nil {
					return fmt.Errorf("dns.servers[%d].expectIps[%d] is invalid", i, j)
				}
			}
		}
	}
	if dns.QueryStrategy != nil && *dns.QueryStrategy != "UseIP" && *dns.QueryStrategy != "UseIPv4" && *dns.QueryStrategy != "UseIPv6" {
		return errors.New("dns.queryStrategy is invalid")
	}
	return nil
}

func registerUpdateNodeDNS(api huma.API, w nodeUpdateWriter, fleetNodes *fleet.Nodes) {
	type pathInput struct {
		ID string `path:"id"`
	}
	huma.Register(api, huma.Operation{OperationID: "updateNodeDNS", Method: http.MethodPut, Path: "/api/nodes/{id}/dns", Tags: []string{"nodes"}}, func(ctx context.Context, in *pathInput) (*struct{ Body nodes.PublicNode }, error) {
		id, e := uuid.Parse(in.ID)
		if e != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", "invalid node id"))
		}
		raw, _ := httpjson.ParsedJSON(ctx)
		if e = validateNodeDNS(raw); e != nil {
			return nil, httpjson.Refused(400, kernel.Refuse("VALIDATION_ERROR", e.Error()))
		}
		p := nodeUpdatePatch{HasDNS: true}
		var body map[string]json.RawMessage
		_ = json.Unmarshal(raw, &body)
		p.DNS = body["dns"]
		if e = w.Update(ctx, id, p); errors.Is(e, pgx.ErrNoRows) {
			return nil, httpjson.MissingID("Node", in.ID)
		} else if e != nil {
			return nil, e
		}
		row, ok, e := fleetNodes.Live(ctx, id)
		if e != nil {
			return nil, fmt.Errorf("read live node: %w", e)
		}
		if !ok {
			return nil, httpjson.MissingID("Node", in.ID)
		}
		return &struct{ Body nodes.PublicNode }{Body: nodes.CreatedNode(row)}, nil
	})
	path := api.OpenAPI().Paths["/api/nodes/{id}/dns"]
	path.Put = documentNodeWrite(path.Put, dnsEditorBody())
}
