package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	viewusers "github.com/icecompany-tech/iceslab/apps/panel/internal/views/users"
)

// UserEndpointsOptions enables the independent operator comparison. Origin
// is SUBSCRIPTION_PUBLIC_URL, falling back to PUBLIC_URL, from trusted config.
type UserEndpointsOptions struct {
	Origin     string
	PathPrefix string
	// Authoritative, when set, serves the same authenticated Fastify route.
	Authoritative http.Handler
}

type userEndpointReader struct {
	pool   *pgxpool.Pool
	clock  kernel.Clock
	config UserEndpointsOptions
}

func registerUserEndpoints(api huma.API, pool *pgxpool.Pool, clock kernel.Clock, cfg UserEndpointsOptions) {
	if cfg.PathPrefix == "" {
		cfg.PathPrefix = "/sub"
	}
	viewusers.RegisterEndpoints(api, userEndpointReader{pool, clock, cfg}, cfg.Authoritative)
}

func (r userEndpointReader) Endpoints(ctx context.Context, id uuid.UUID) (contract.EndpointList, error) {
	result, err := topologySnapshot(ctx, r.pool, func(tx pgx.Tx) (contract.EndpointList, error) {
		u, token, found, err := users.NewReader(tx).EndpointUser(ctx, id)
		if err != nil {
			return contract.EndpointList{}, fmt.Errorf("read endpoint user: %w", err)
		}
		if !found {
			return contract.EndpointList{}, kernel.Refuse("NOT_FOUND", "user not found")
		}
		if err := (mirror.Subscriber{User: u}).SubscriptionAccess(); err != nil {
			return contract.EndpointList{}, fmt.Errorf("check subscription access: %w", err)
		}
		groups, err := squads.NewReader(tx).UserSnapshotSquads(ctx, id)
		if err != nil {
			return contract.EndpointList{}, fmt.Errorf("load endpoint squads: %w", err)
		}
		data, err := snapshot.OperatorCatalog(ctx, tx, id, u, groups, func(hosts []snapshot.DirectHost) ([]snapshot.DirectHost, error) {
			return filterRegionalHosts(ctx, tx, hosts)
		})
		if err != nil {
			return contract.EndpointList{}, fmt.Errorf("build endpoint catalog: %w", err)
		}
		if err := projectDeviceProfiles(ctx, tx, &data, id); err != nil {
			return contract.EndpointList{}, err
		}
		held := mirror.New(r.clock)
		if err := held.Apply("operator", data, nil); err != nil {
			return contract.EndpointList{}, fmt.Errorf("apply endpoint catalog: %w", err)
		}
		s, ok := held.Lookup(u.TokenSHA256)
		if !ok {
			return contract.EndpointList{}, kernel.Refuse("NOT_FOUND", "subscription not found")
		}
		host, err := appsettings.New(tx).SubscriptionPublicHost(ctx)
		if err != nil {
			return contract.EndpointList{}, fmt.Errorf("load subscription host: %w", err)
		}
		origin := strings.TrimSuffix(r.config.Origin, "/")
		if host != "" {
			origin = "https://" + host
		}
		var link string
		if origin != "" {
			link = origin + r.config.PathPrefix + "/" + token
		}
		return s.OperatorEndpoints(r.clock.Now(), link)
	})
	if errors.Is(err, mirror.ErrDirectUnsupported) || errors.Is(err, mirror.ErrConfigUnavailable) || errors.Is(err, mirror.ErrCatalogUnavailable) {
		return contract.EndpointList{}, viewusers.ErrEndpointPreparation
	}
	return result, err
}
