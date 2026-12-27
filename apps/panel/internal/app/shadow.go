package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profiles"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/regions"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routepolicies"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routingpresets"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	viewgeosets "github.com/icecompany-tech/iceslab/apps/panel/internal/views/geosets"
	viewhosts "github.com/icecompany-tech/iceslab/apps/panel/internal/views/hosts"
	viewoutbounds "github.com/icecompany-tech/iceslab/apps/panel/internal/views/namedoutbounds"
	viewnodes "github.com/icecompany-tech/iceslab/apps/panel/internal/views/nodes"
	viewprofiles "github.com/icecompany-tech/iceslab/apps/panel/internal/views/profiles"
	viewusers "github.com/icecompany-tech/iceslab/apps/panel/internal/views/users"
)

// ShadowRoutes are the core's reads on Go, slice 1 of C2. Nothing routes a client
// here: clients are answered by the old backend until the switch, and only the
// comparison in parity asks these. Every read uses the authenticated group. Redis holds
// what the nodes said in their last polls; the clock is a parameter, so a comparison
// can freeze it where the old backend's run froze it. The agent is asked through
// agent; a comparison gives it the old run's stub.
func ShadowRoutes(pool *pgxpool.Pool, rdb *redis.Client, clock kernel.Clock, agent fleet.Agent, version string, caller verifier, endpoints ...UserEndpointsOptions) *Shadow {
	return operatorRoutes(pool, rdb, clock, agent, version, caller, nil, endpoints...)
}

func operatorRoutes(pool *pgxpool.Pool, rdb *redis.Client, clock kernel.Clock, agent fleet.Agent, version string, caller verifier, writes func(huma.API), endpoints ...UserEndpointsOptions) *Shadow {
	s := &Shadow{main: http.NewServeMux(), lookups: http.NewServeMux()}
	api := humago.New(s.main, apiConfig(version))
	lookups := humago.New(s.lookups, apiConfig(version))
	api.UseMiddleware(limitReadPathParams)
	lookups.UseMiddleware(limitReadPathParams)
	pools := topology.NewReader(pool)
	nodes := fleet.NewNodes(pool)
	if writes != nil {
		writes(api)
	}
	secured := authenticatedReads(api, caller)
	if len(endpoints) == 1 {
		registerUserEndpoints(secured, pool, clock, endpoints[0])
	}
	regions.Register(secured, fleet.NewRegions(pool))
	bindings.Register(secured, bindings.New(bindings.NewDBStore(pool), nodes))
	routepolicies.Register(secured, routepolicies.New(routepolicies.NewDBStore(pool)))
	routingpresets.Register(secured, routingpresets.New(routingpresets.NewDBStore(pool)))
	registerTopologyReads(secured, pool)
	squads.Register(secured, squads.New(squads.NewDBStore(pool), pools))
	roster := users.New(users.NewDBStore(pool), users.NodeNamesFunc(nodes.UndeletedNames), fleet.NewPresence(pool, rdb), metering.NewTraffic(pool), metering.NewUsage(pool), clock)
	users.Register(secured, roster)
	users.RegisterLookups(authenticatedReads(lookups, caller), roster)
	viewusers.Register(secured, viewusers.New(subscribers.NewPresets(pool), routing.NewPresets(pool), appsettings.New(pool), delivery.NewRequests(pool)))
	profiles.Register(secured, profiles.New(profiles.NewDBStore(pool)))
	viewprofiles.Register(secured, viewprofiles.New(catalog.NewProfiles(pool), nodes, subscribers.NewReach(pool)))
	viewhosts.Register(secured, viewhosts.New(catalog.NewHosts(pool), nodes, pools, subscribers.NewReach(pool), delivery.NewFetches(pool)))
	geo := routing.NewGeoSets(pool)
	geosets.Register(secured, geosets.New(geo))
	geoView := viewgeosets.New(geo, routing.RoutePolicies(pool), pools, nodes, provisioning.NewPins(pool))
	viewgeosets.Register(secured, geoSnapshotReader{pool, geo})
	viewnodes.Register(secured, viewnodes.New(viewnodes.Parts{
		Nodes: nodes, Presence: fleet.NewPresence(pool, rdb), Pushes: provisioning.NewPushes(pool), Topology: pools,
		Pushed: catalog.NewPushed(pool), Geo: geoView, People: subscribers.NewPeople(pool), Agent: agent,
		Drawings: provisioning.NewDrawings(pool),
	}))
	viewnodes.RegisterAddressInventory(authenticatedGroup(api, caller, nil, observationSession), addressinventory.New(pool), clock)
	viewoutbounds.Register(secured, snapshotCollection[viewoutbounds.Outbound]{pool, func(tx pgx.Tx) collection[viewoutbounds.Outbound] {
		return viewoutbounds.New(routing.NamedOutbounds(tx), topology.NewReader(tx))
	}})
	s.patterns = make(map[string]bool)
	for pattern := range api.OpenAPI().Paths {
		s.patterns[pattern] = true
	}
	for pattern := range lookups.OpenAPI().Paths {
		s.patterns[pattern] = true
	}
	s.mainSpec = api.OpenAPI()
	s.lookupSpec = lookups.OpenAPI()
	return s
}

// Shadow is the shadow routes on two routers: the lookups of users by natural key
// on their own, since Go's router refuses them next to /api/users/{id}/<tail>.
type Shadow struct {
	main, lookups *http.ServeMux
	patterns      map[string]bool
	mainSpec      *huma.OpenAPI
	lookupSpec    *huma.OpenAPI
}

// OpenAPIJSON returns the operator document produced by the same Huma APIs that
// serve the stand. The lookup API is merged here because it has a separate
// mux (the Go mux cannot disambiguate natural-key paths beside {id} paths).
func (s *Shadow) OpenAPIJSON() ([]byte, error) {
	if s == nil || s.mainSpec == nil || s.lookupSpec == nil {
		return nil, fmt.Errorf("operator OpenAPI is not initialized")
	}
	mainBlob, err := s.mainSpec.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal operator OpenAPI: %w", err)
	}
	lookupBlob, err := s.lookupSpec.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("marshal operator lookup OpenAPI: %w", err)
	}
	var mainDoc, lookupDoc map[string]any
	if err := json.Unmarshal(mainBlob, &mainDoc); err != nil {
		return nil, fmt.Errorf("decode operator OpenAPI: %w", err)
	}
	if err := json.Unmarshal(lookupBlob, &lookupDoc); err != nil {
		return nil, fmt.Errorf("decode operator lookup OpenAPI: %w", err)
	}
	if err := mergeOpenAPIDoc(mainDoc, lookupDoc); err != nil {
		return nil, err
	}
	if err := addManualOperations(mainDoc); err != nil {
		return nil, err
	}
	requireParsedBodies(mainDoc)
	merged, err := json.Marshal(mainDoc)
	if err != nil {
		return nil, fmt.Errorf("encode operator OpenAPI: %w", err)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, merged, "", "  "); err != nil {
		return nil, fmt.Errorf("indent operator OpenAPI: %w", err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// ParseBody consumes JSON before Huma handles these operations. Setting
// Required on the live operation would make Huma read the empty stream
// again. Only annotate the independent document exported to clients.
func requireParsedBodies(doc map[string]any) {
	paths, _ := doc["paths"].(map[string]any)
	for _, raw := range paths {
		item, _ := raw.(map[string]any)
		for _, method := range []string{"post", "put", "patch"} {
			op, _ := item[method].(map[string]any)
			body, _ := op["requestBody"].(map[string]any)
			if body == nil {
				continue
			}
			switch op["operationId"] {
			case "reorderHosts",
				"createNamedOutbound",
				"updateNamedOutbound",
				"createNodePolicy",
				"updateNodePolicy",
				"createProfile",
				"updateProfile",
				"restoreProfileRevision",
				"createRegion",
				"updateRegion",
				"createRoutePolicy",
				"updateRoutePolicy",
				"createRoutingPreset",
				"updateRoutingPreset",
				"createSquad",
				"reorderSquads",
				"updateSquad",
				"createSubscriptionRule",
				"reorderSubscriptionRules",
				"testSubscriptionRules",
				"updateSubscriptionRule",
				"createSubscriptionTemplate",
				"dryRunSubscriptionTemplate",
				"importSubscriptionTemplate",
				"updateSubscriptionTemplate",
				"restoreSubscriptionTemplateRevision",
				"createUser",
				"bulkUsers",
				"updateUser":
				body["required"] = true
			}
		}
	}
}

func mergeOpenAPIDoc(base, extra map[string]any) error {
	for _, section := range []string{"paths", "components"} {
		if err := mergeOpenAPISection(base, extra, section); err != nil {
			return err
		}
	}
	return nil
}

func mergeOpenAPISection(base, extra map[string]any, section string) error {
	other, ok := extra[section].(map[string]any)
	if !ok {
		return nil
	}
	current, ok := base[section].(map[string]any)
	if !ok {
		base[section] = other
		return nil
	}
	for key, value := range other {
		if old, exists := current[key]; exists {
			if section == "components" && key == "schemas" {
				oldSchemas, oldOK := old.(map[string]any)
				newSchemas, newOK := value.(map[string]any)
				if oldOK && newOK {
					for name, schema := range newSchemas {
						if prior, found := oldSchemas[name]; found && !reflect.DeepEqual(prior, schema) {
							return fmt.Errorf("operator OpenAPI conflict in components.schemas.%s", name)
						}
						oldSchemas[name] = schema
					}
					continue
				}
			}
			if !reflect.DeepEqual(old, value) {
				return fmt.Errorf("operator OpenAPI conflict in %s.%s", section, key)
			}
			continue
		}
		current[key] = value
	}
	return nil
}

// lookupPrefix starts every lookup path; the old router took the static segment first.
const lookupPrefix = "/api/users/by-"

func (s *Shadow) router(r *http.Request) *http.ServeMux {
	if strings.HasPrefix(r.URL.Path, lookupPrefix) {
		// A by-* segment that matches no registered lookup may still be the
		// ID on a route such as /api/users/{id}/usage.
		if _, pattern := s.lookups.Handler(r); pattern != "" {
			return s.lookups
		}
	}
	return s.main
}

// ServeHTTP answers on the router the path belongs to.
func (s *Shadow) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.router(r).ServeHTTP(w, r) }

// Handles says whether a route here answers the request.
func (s *Shadow) Handles(r *http.Request) bool {
	_, pattern := s.router(r).Handler(r)
	return pattern != ""
}
