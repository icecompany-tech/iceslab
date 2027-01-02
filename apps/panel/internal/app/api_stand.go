package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/tokens"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilehistory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/recipes"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/panelsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/preview"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/srr"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/regions"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/journal/audit"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/system"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/namedoutbounds"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routepolicies"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routingpresets"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/rulesets"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/devices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/dashboard"
	operatorqueues "github.com/icecompany-tech/iceslab/apps/panel/internal/views/queues"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/sessions"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/torrents"
)

// RunAPIStand serves the implemented operator API against the stand's stores.
func RunAPIStand(ctx context.Context, cfg settings.APIStand, notify settings.Notifications, version string, logger *slog.Logger) error {
	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	var agent *fleet.UserTransport
	defer func() {
		if agent != nil {
			agent.CloseIdleConnections()
		}
	}()
	return runHTTPRole(ctx, startCtx, cfg.Settings, version, logger.With("role", "api"), func(p Parts, pool *pgxpool.Pool) (http.Handler, error) {
		writer, err := newUserManagementWriter(pool, notify, logger)
		if err != nil {
			return nil, fmt.Errorf("initialize operator writes: %w", err)
		}
		writer.OnAccessCommitted = p.refreshSubscriptions
		agent = fleet.NewUserTransport(fleet.NewNodes(pool))
		return newAPIStandHandler(p, pool, agent, writer, cfg)
	})
}

func newAPIStandHandler(p Parts, pool *pgxpool.Pool, agent *fleet.UserTransport, writers *operatorWriters, cfg settings.APIStand) (http.Handler, error) {
	routes, err := newStandRoutes(p, pool, agent, writers, cfg)
	if err != nil {
		return nil, err
	}
	edge, policy, clientIP := edgeGatesWithReadiness(p, routes.health.onGateUnavailable)
	if err := registerOperatorSessions(routes.api, p, pool, cfg, clientIP); err != nil {
		return nil, err
	}
	registerNodeRedeem(routes.api, p, pool, cfg, clientIP)
	registerHeartbeat(routes.api, p, pool, writers, cfg.HeartbeatPerMinute, clientIP)
	gated := edge.Wrap(func(*http.Request) bool { return true }, policy.Wrap(edge.RouteLimits(routes.api, routes.api.Handles)))
	return withLiveness(p.Version, measureDashboard(routes.windows, routes.api, gated)), nil
}

type standRoutes struct {
	api     *Shadow
	health  readiness
	windows *dashboard.Windows
}

// newStandRoutes is shared by the HTTP stand and the offline OpenAPI exporter.
// Only the HTTP entry point mounts sessions, agent handlers and rate gates.
func newStandRoutes(p Parts, pool *pgxpool.Pool, agent *fleet.UserTransport, writers *operatorWriters, cfg settings.APIStand) (*standRoutes, error) {
	endpoints := UserEndpointsOptions{Origin: cfg.PublicOrigin, PathPrefix: cfg.PathPrefix}
	health := readiness{
		database: func(ctx context.Context) bool { return pool.Ping(ctx) == nil },
		redis: func(ctx context.Context) bool {
			pong, err := p.Redis.Ping(ctx).Result()
			return err == nil && pong == "PONG"
		},
	}
	pagePreview, err := preview.New(pool, p.Redis, preview.Config{PanelOrigin: cfg.PanelOrigin, SubscriptionOrigin: cfg.PublicOrigin, PathPrefix: cfg.PathPrefix})
	if err != nil {
		return nil, fmt.Errorf("initialize subscription preview: %w", err)
	}
	clock := kernel.SystemClock{}
	windows := dashboard.NewWindows(clock.Now())
	nodeIP := newInstallPanelIP(cfg.PanelPublicIP)
	nodeWriter := nodecreate.NewWriter(pool, nodeMaterials{version: p.Version, email: cfg.ACMEEmail, clock: clock}, writers)
	readsAndWrites := operatorRoutes(pool, p.Redis, kernel.SystemClock{}, agent, p.Version, p.Auth, func(api huma.API) {
		public := publicOperatorRoutes(api)
		registerLegacyCoreFiles(public)
		health.register(public)
		appsettings.RegisterPublic(public, appsettings.New(pool))
		operations := authenticatedRoutes(api, p.Auth, func(ctx huma.Context, next func(huma.Context)) {
			if ctx.Method() == http.MethodGet || ctx.Method() == http.MethodHead {
				next(ctx)
				return
			}
			httpjson.ParseBody(ctx, next)
		})
		tokens.Register(authenticatedGroup(api, p.Auth, nil, tokenManagementSession), authenticatedGroup(api, p.Auth, httpjson.ParseBody, tokenManagementSession), tokens.New(pool, recordTokenChange(p)))
		preview.Register(operations, public, pagePreview)
		recipeStore := recipes.NewStore(pool)
		recipes.RegisterReads(operations, recipeStore)
		recipes.RegisterProfileRecipe(operations, catalog.NewProfiles(pool))
		recipes.RegisterWrites(operations, recipeStore)
		coreCatalog := corereleases.New(pool)
		corereleases.RegisterReads(authenticatedGroup(api, p.Auth, nil, coreReleaseAdmin), authenticatedGroup(api, p.Auth, nil, coreReleaseSession), coreCatalog)
		corereleases.RegisterWrites(authenticatedGroup(api, p.Auth, httpjson.ParseBody, coreReleaseAdmin), coreCatalog)
		registerAddressExpectation(api, p, pool, cfg.PanelOrigin, clock)
		registerIPChecks(api, p, pool, cfg.PanelOrigin, clock)
		registerProductAccess(api, p, pool, writers, cfg.PanelOrigin, clock)
		registerRegionalPool(api, p, pool, hostDependencies{writers: writers}, cfg.PanelOrigin, clock)
		registerSharedPool(api, p, pool, cfg.PanelOrigin)
		coreStore := coreinstall.NewStore(pool)
		coreinstall.RegisterReads(operations, coreStore)
		coreinstall.RegisterCreate(operations, func(ctx context.Context, nodeID uuid.UUID, req coreinstall.BinaryRequest, principal kernel.Principal) (coreinstall.Record, error) {
			opID, err := uuid.Parse(principal.AdminID)
			if err != nil || opID == uuid.Nil {
				return coreinstall.Record{}, kernel.Refuse("ACTOR_REQUIRED", "operator identity is unavailable")
			}
			if nodeID == uuid.Nil {
				return coreinstall.Record{}, kernel.Refuse("NODE_NOT_FOUND", "node not found")
			}
			input := coreinstall.BinaryCreateInput{RequestID: req.RequestID, NodeID: nodeID, OperatorID: opID, Engine: req.Engine, Release: req.Release}
			record, replay, err := coreStore.Replay(ctx, input, req.Recipe)
			if errors.Is(err, fleet.ErrCoreInstallNodeNotFound) {
				return coreinstall.Record{}, kernel.Refuse("NODE_NOT_FOUND", "node not found")
			}
			if err != nil {
				return coreinstall.Record{}, fmt.Errorf("read existing core installation: %w", err)
			}
			if replay {
				return record, nil
			}
			if agent == nil {
				return coreinstall.Record{}, errors.New("node transport unavailable")
			}
			health, err := agent.PollHealth(ctx, nodeID)
			if err != nil {
				return coreinstall.Record{}, kernel.Refuse("NODE_UNREACHABLE", "node is unreachable")
			}
			if health.Arch == "" {
				return coreinstall.Record{}, kernel.Refuse("UNSUPPORTED_ARCH", "node architecture is unknown")
			}
			if (req.Engine == "tproxy-server" && health.Arch != "amd64") || (req.Engine == "naive" && health.Arch == "armv7") {
				return coreinstall.Record{}, kernel.Refuse("UNSUPPORTED_ARCH", "engine is not supported on node architecture")
			}
			nodes := fleet.NewNodes(pool)
			node, found, err := nodes.PollNode(ctx, nodeID)
			if err != nil || !found {
				return coreinstall.Record{}, kernel.Refuse("NODE_NOT_FOUND", "node not found")
			}
			input.Arch, input.Address, input.IssuedAt = health.Arch, node.Address, time.Now().UTC()
			var result coreinstall.BinaryCreateResult
			if len(req.Recipe) > 0 {
				if _, e := corereleases.ResolveRecipeInstall(req.Engine, req.Recipe); e != nil {
					return coreinstall.Record{}, kernel.Refuse("RECIPE_INVALID", "recipe is invalid")
				}
				result, err = coreStore.CreateRecipe(ctx, nodes, input, req.Recipe)
			} else {
				result, err = coreStore.CreateBinary(ctx, nodes, input, corereleases.New(pool))
			}
			if err != nil {
				return coreinstall.Record{}, fmt.Errorf("create core installation: %w", err)
			}
			if !result.Existing {
				dispatched, dispatchErr := coreinstall.DispatchBinary(ctx, pool, agent, result)
				operation := coreInstallOperation(coreinstall.Operation{
					ID: result.ID.String(), Engine: result.Engine, Status: result.Status, ExpiresAt: result.ExpiresAt,
				}, result.Ticket)
				var patch *coreinstall.Patch
				now := time.Now().UTC()
				if dispatchErr != nil {
					patch = coreinstall.DispatchFailure(operation, dispatchErr, now)
				} else {
					patch = coreinstall.Reconcile(operation, coreinstall.Node{}, coreinstall.Observation{ID: dispatched.ID, Engine: dispatched.Engine, Status: dispatched.Status, Version: dispatched.Version, ToolsVersion: dispatched.ToolsVersion, Code: dispatched.Code}, false, now)
				}
				if patch != nil {
					if _, applyErr := coreStore.Apply(ctx, result.ID, result.Status, false, patch); applyErr != nil {
						return coreinstall.Record{}, fmt.Errorf("record core installation dispatch: %w", applyErr)
					}
				}
			}
			record, found, err = coreStore.Get(ctx, nodeID, result.ID)
			if err != nil {
				return coreinstall.Record{}, fmt.Errorf("read core installation result: %w", err)
			}
			if !found {
				return coreinstall.Record{}, kernel.Refuse("NODE_NOT_FOUND", "node not found")
			}
			return record, nil
		})
		corereleases.RegisterRecipeSelections(operations, pool)
		registerGeoWrites(operations, authenticatedRoutes(api, p.Auth, nil), pool, writers)
		nodepolicies.RegisterWrites(operations, nodepolicies.NewWriter(pool, policyEditEffects{hostDependencies{writers}, p.Logger}))
		registerCascadeWrites(operations, p, pool, hostDependencies{writers: writers})
		templateStore := templates.New(pool)
		templates.RegisterSamples(operations, templateStore)
		profileArchive := profilehistory.New(pool)
		profilehistory.RegisterReads(operations, profileArchive)
		profilehistory.RegisterRestore(operations, profileArchive, profileEditEffects{hostDependencies{writers}})
		profilehistory.RegisterUpdate(operations, profileArchive, profileEditEffects{hostDependencies{writers}})
		templates.RegisterReads(operations, authenticatedGroup(api, p.Auth, nil, templateHistorySession), templateStore)
		templates.RegisterWrites(operations, authenticatedGroup(api, p.Auth, httpjson.ParseBody, templateHistorySession), templateStore)
		panelsettings.RegisterEdit(operations, func(ctx context.Context, edits []appsettings.Edit) error {
			return appsettings.Save(ctx, pool, edits, recordSettings(p))
		})
		panelsettings.RegisterProbe(operations, appsettings.New(pool), cfg.PublicOrigin, cfg.PathPrefix)
		panelsettings.RegisterRead(operations, appsettings.New(pool), subscribers.NewPeople(pool), cfg.PathPrefix)
		srr.Register(operations, srr.NewStore(pool))
		system.Register(operations, system.NewReleases(p.Version, cfg.GitHubRepo, cfg.GitHubToken))
		dashboard.RegisterStats(operations, windows, clock)
		overview := dashboard.NewOverview(pool, p.Redis, clock)
		dashboard.RegisterOverview(operations, overview)
		deviceSession := authenticatedSessionRoutes(api, p.Auth)
		dashboard.RegisterInsights(operations, deviceSession, overview)
		operatorqueues.Register(operations, operatorqueues.NewStore(pool))
		observationReads := authenticatedGroup(api, p.Auth, nil, observationSession)
		observationWrites := authenticatedGroup(api, p.Auth, httpjson.ParseBody, observationSession)
		torrents.Register(observationReads, observationWrites, torrents.New(pool, p.Redis, clock))
		var liveAgent sessionAgent
		if agent != nil {
			liveAgent = agent
		}
		liveSessions := newSessionService(p, pool, liveAgent)
		sessions.Register(observationReads, observationWrites, liveSessions, liveSessions)
		audit.Register(authenticatedGroup(api, p.Auth, nil, auditLogSession), audit.NewStore(pool))
		registerUserWrites(operations, writers.UserWriter, []string{cfg.PanelOrigin})
		users.RegisterLifecycle(operations, writers.UserWriter)
		squads.RegisterWrites(originCheckedField(operations, []string{cfg.PanelOrigin}, "policyIds", "exitAcl"), writers.squads)
		bindings.RegisterHostReorder(operations, bindings.NewHostOrder(pool))
		bindings.RegisterCreate(operations, bindings.NewCreateWriter(pool, hostDependencies{writers: writers}))
		bindings.RegisterUpdate(operations, bindings.NewUpdateWriter(pool, hostDependencies{writers: writers}))
		bindings.RegisterDelete(operations, bindings.NewDeleteWriter(pool, hostDependencies{writers: writers}))
		hostWriter := hostcreate.NewWriter(pool, hostDependencies{writers: writers})
		registerCreateHost(operations, hostWriter)
		registerDeleteHost(operations, hostWriter)
		registerUpdateHost(operations, hostWriter)
		registerProfileKeypair(operations)
		registerTestConnect(operations, newProfileConnectService(newProfileConnectProjection(pool), profileConnectPeer{peers: cfg.ProfileConnectPeers}))
		registerCreateProfile(operations, profilecreate.NewWriter(pool, writers))
		registerDeleteProfile(operations, profilecreate.NewDeleteWriter(pool, writers.nodes))
		registerCreateNode(operations, nodeWriter, cfg.PanelOrigin, nodeIP.resolve, p.Alerts)
		registerNodeBootstrap(operations, pool, nodeMaterials{version: p.Version, email: cfg.ACMEEmail, clock: clock}, cfg.PanelOrigin)
		registerNodeCertificateRotate(operations, pool, agent)
		registerHysteriaTLSRotate(operations, hysteriaTLSWriter{pool: pool, queue: writers.nodes})
		registerNodePortCheck(operations, nodePortCheckWriter{pool: pool})
		registerDisableNodeWarp(operations, nodeWarpWriter{pool: pool, queue: writers.nodes}, fleet.NewNodes(pool))
		registerNodeWarp(operations, warpRegisterWriter{pool: pool, queue: writers.nodes}, fleet.NewNodes(pool))
		registerDeleteNode(operations, pool, writers.notifications)
		registerUpdateNode(operations, nodeUpdateWriter{pool: pool, queue: writers.nodes}, fleet.NewNodes(pool))
		registerUpdateNodeDNS(operations, nodeUpdateWriter{pool: pool, queue: writers.nodes}, fleet.NewNodes(pool))
		regions.RegisterWrites(operations, fleet.NewRegions(pool))
		routepolicies.RegisterWrites(operations, routepolicies.NewWriter(pool, topology.RoutingReferences{}, writers.nodes))
		routingpresets.RegisterWrites(operations, routingpresets.NewWriter(pool, subscribers.PresetReferences{}))
		rulesets.Register(operations, rulesets.NewStore(pool))
		namedoutbounds.RegisterWrites(operations, namedoutbounds.NewWriter(pool, topology.RoutingReferences{}, writers.nodes))
		devices.Register(operations, deviceSession, devices.NewStore(pool, p.Settings.Snapshot.HWIDMaxDevices))
	}, endpoints)
	return &standRoutes{api: readsAndWrites, health: health, windows: windows}, nil
}
