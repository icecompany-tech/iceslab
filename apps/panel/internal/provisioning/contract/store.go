package contract

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/render"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

type store struct{ queries *sqlcgen.Queries }

type greMaterialSource struct {
	db        sqlcgen.DBTX
	transport greGenerationReader
	now       func() time.Time
	endpoint  greEndpointReader
	admitted  func() bool
}

type greGenerationReader interface {
	ReadGREGeneration(context.Context, uuid.UUID) (wire.GREGeneration, error)
}

type greEndpointReader func(context.Context, sqlcgen.DBTX, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, int32, uuid.UUID, uuid.UUID, time.Time) (wire.ChainGRETunnel, time.Time, error)

func defaultGREEndpoint(ctx context.Context, db sqlcgen.DBTX, cascade, from, to, node uuid.UUID, tag int32, fromGeneration, toGeneration uuid.UUID, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
	material, expires, err := topology.ActiveGREEndpoint(ctx, db, cascade, from, to, node, tag, fromGeneration, toGeneration, at)
	if err != nil {
		return wire.ChainGRETunnel{}, time.Time{}, fmt.Errorf("read active GRE endpoint: %w", err)
	}
	return material, expires, nil
}

func (s greMaterialSource) ActiveGREMaterial(ctx context.Context, cascade, from, to, node uuid.UUID, tag int32, at time.Time) (wire.ChainGRETunnel, error) {
	admitted := s.admitted
	if admitted == nil {
		admitted = topology.GREApplyAdmitted
	}
	if !admitted() {
		return wire.ChainGRETunnel{}, fmt.Errorf("GRE production apply is not admitted")
	}
	fromGeneration, err := s.transport.ReadGREGeneration(ctx, from)
	if err != nil {
		return wire.ChainGRETunnel{}, fmt.Errorf("read GRE source generation: %w", err)
	}
	toGeneration, err := s.transport.ReadGREGeneration(ctx, to)
	if err != nil {
		return wire.ChainGRETunnel{}, fmt.Errorf("read GRE target generation: %w", err)
	}
	readyAt := time.Now().UTC()
	if s.now != nil {
		readyAt = s.now().UTC()
	}
	if readyAt.Before(at) {
		readyAt = at
	}
	endpoint := s.endpoint
	if endpoint == nil {
		endpoint = defaultGREEndpoint
	}
	material, expires, err := endpoint(ctx, s.db, cascade, from, to, node, tag,
		fromGeneration.Generation, toGeneration.Generation, readyAt)
	if err != nil {
		return wire.ChainGRETunnel{}, fmt.Errorf("read active GRE endpoint after mTLS generations: %w", err)
	}
	if !expires.After(readyAt) {
		return wire.ChainGRETunnel{}, fmt.Errorf("active GRE lease expired before rendering")
	}
	return material, nil
}

// EnsureNodeChainSecret preserves the first writer's secret and never revives a deleted node.
func EnsureNodeChainSecret(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID) error {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return fmt.Errorf("generate node chain secret: %w", err)
	}
	err := fleet.InitializeNodeChainSecret(ctx, conn, node, secret)
	if err != nil {
		return fmt.Errorf("store node chain secret: %w", err)
	}
	return nil
}

// NewPins reads Provisioning's pins.
func NewPins(db sqlcgen.DBTX) *Pins { return &Pins{store: &store{queries: sqlcgen.New(db)}} }

func (s *store) geoPins(ctx context.Context, set uuid.UUID, nodes []uuid.UUID) (map[uuid.UUID]Pin, error) {
	rows, err := s.queries.GeoPins(ctx, sqlcgen.GeoPinsParams{GeoSetID: set, NodeIds: nodes})
	if err != nil {
		return nil, fmt.Errorf("geo pins: %w", err)
	}
	out := make(map[uuid.UUID]Pin, len(rows))
	for _, r := range rows {
		out[r.NodeID] = Pin{VersionID: r.VersionID}
	}
	return out, nil
}

// NewPushes reads the push state Provisioning keeps on the nodes.
func NewPushes(db sqlcgen.DBTX) *Pushes { return &Pushes{store: &store{queries: sqlcgen.New(db)}} }

func (s *store) syncOf(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]NodeSync, error) {
	rows, err := s.queries.NodeSync(ctx, nodes)
	if err != nil {
		return nil, fmt.Errorf("node sync: %w", err)
	}
	out := make(map[uuid.UUID]NodeSync, len(rows))
	for _, r := range rows {
		out[r.ID] = NodeSync{
			LastInboundSyncAt: r.LastInboundSyncAt, LastError: r.LastInboundSyncError,
			Desired: r.DesiredRevision, Applied: r.AppliedRevision, ConfigChangedAt: r.ConfigChangedAt,
		}
	}
	return out, nil
}

// NewDrawings reads what a push is built from.
func NewDrawings(pool *pgxpool.Pool) *Drawings { return &Drawings{r: rendererFor(pool, nil)} }

// NewEntryDrawings binds all sources to the caller's read-only Repeatable Read
// transaction, opened after taking the node's entry delivery lock.
func NewEntryDrawings(tx pgx.Tx) *EntryDrawings {
	return &EntryDrawings{db: tx, pushes: NewPushes(tx)}
}

func rendererFor(db sqlcgen.DBTX, asOf *time.Time) *render.Renderer {
	nodes := fleet.NewNodes(db)
	pushed := catalog.NewPushed(db)
	reader := topology.NewReader(db)
	policies := routing.RoutePolicies(db)
	gates := subscribers.NewGates(db, subscribers.GateSources{Topology: reader, Bindings: pushed, Policies: policies, Nodes: nodes})
	if asOf != nil {
		gates = gates.At(*asOf)
	}
	return render.New(pushed, nodes).WithChain(render.ChainSources{
		Topology: reader, Policies: policies, Outbounds: routing.NewOutbounds(db), Nodes: nodes,
		Gates: gates, GRE: greMaterialSource{db: db, transport: fleet.NewUserTransport(nodes), now: time.Now},
	})
}

// InboundRequest reads the same native sources as the drawing view from one
// read-only snapshot, using the caller's expiry boundary for entry gates.
func InboundRequest(ctx context.Context, tx pgx.Tx, node uuid.UUID, at time.Time) (*wire.ApplyInboundsRequest, error) {
	req, err := rendererFor(tx, &at).Request(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("render inbound request: %w", err)
	}
	return req, nil
}

// MoveGeoPin moves a node to one verified version and reports whether its intent changed.
func MoveGeoPin(ctx context.Context, tx pgx.Tx, node, set, version uuid.UUID) (bool, error) {
	n, e := sqlcgen.New(tx).MoveGeoPin(ctx, sqlcgen.MoveGeoPinParams{NodeID: node, SetID: set, VersionID: version})
	if e != nil {
		return false, fmt.Errorf("move geo pin: %w", e)
	}
	return n != 0, nil
}

func RecordNodeEdit(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if err := sqlcgen.New(tx).RecordNodeEdit(ctx, id); err != nil {
		return fmt.Errorf("record node configuration revision: %w", err)
	}
	return nil
}
