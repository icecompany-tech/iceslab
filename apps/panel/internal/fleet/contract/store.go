package contract

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type store struct {
	queries *sqlcgen.Queries
	db      sqlcgen.DBTX
}

// NewNodes reads Fleet's table.
func NewNodes(db sqlcgen.DBTX) *Nodes { return &Nodes{store: &store{queries: sqlcgen.New(db), db: db}} }

func (n *Nodes) operatorIdentity(ctx context.Context, address string) (panelClientMaterial, error) {
	row, err := n.store.queries.OperatorNodeIdentity(ctx, address)
	if err != nil || row.PanelClientCertPem == nil || row.PanelClientKeyPem == nil {
		return panelClientMaterial{}, ErrAgentUnavailable
	}
	return panelClientMaterial{ca: row.CertPem, cert: *row.PanelClientCertPem, key: *row.PanelClientKeyPem}, nil
}

// Regions reads the region directory.
type Regions struct{ queries *sqlcgen.Queries }

// NewRegions reads from Fleet's tables.
func NewRegions(pool *pgxpool.Pool) *Regions { return &Regions{queries: sqlcgen.New(pool)} }

// List follows the database's name order and counts every node with the region ID.
func (s *Regions) List(ctx context.Context) ([]Region, error) {
	rows, err := s.queries.ListRegions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list regions: %w", err)
	}
	out := make([]Region, 0, len(rows))
	for _, row := range rows {
		out = append(out, Region{
			ID: row.ID, Name: row.Name, Code: row.Code,
			CreatedAt: httpjson.ISO(row.CreatedAt), UpdatedAt: httpjson.ISO(row.UpdatedAt),
			NodeCount: row.NodeCount,
		})
	}
	return out, nil
}

func regionResult(row sqlcgen.Region, err error) (SavedRegion, error) {
	if err != nil {
		return SavedRegion{}, regionError(err)
	}
	return SavedRegion{
		ID: row.ID, Name: row.Name, Code: row.Code,
		CreatedAt: httpjson.ISO(row.CreatedAt), UpdatedAt: httpjson.ISO(row.UpdatedAt),
	}, nil
}

func regionError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRegionMissing
	}
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" {
		switch constraint.ConstraintName {
		case "regions_name_key":
			return ErrRegionNameTaken
		case "regions_code_key":
			return ErrRegionCodeTaken
		}
	}
	return fmt.Errorf("save region: %w", err)
}

func (s *Regions) Create(ctx context.Context, name, code string) (SavedRegion, error) {
	return regionResult(s.queries.CreateRegion(ctx, sqlcgen.CreateRegionParams{Name: name, Code: code}))
}

func (s *Regions) Update(ctx context.Context, id uuid.UUID, name, code *string) (SavedRegion, error) {
	// Like Prisma's empty update, also preserve the previous updated_at.
	if name == nil && code == nil {
		return regionResult(s.queries.GetRegion(ctx, id))
	}
	return regionResult(s.queries.UpdateRegion(ctx, sqlcgen.UpdateRegionParams{ID: id, Name: name, Code: code}))
}

func (s *Regions) Delete(ctx context.Context, id uuid.UUID) error {
	if _, err := s.queries.DeleteRegion(ctx, id); err != nil {
		return regionError(err)
	}
	return nil
}

func (s *store) names(ctx context.Context, ids []uuid.UUID, includeDeleted bool) (map[uuid.UUID]string, error) {
	rows, err := s.queries.NodeNames(ctx, sqlcgen.NodeNamesParams{Ids: ids, IncludeDeleted: includeDeleted})
	if err != nil {
		return nil, fmt.Errorf("node names: %w", err)
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

// SupportsPersonalSource reads the last persisted health inventory. It is
// deliberately not a transport check: attaching a personal source must not
// turn an operator write into an agent probe. Missing, false, malformed, or
// stale-by-shape capability data is unsupported; only an explicit JSON true
// admits the feature.
func SupportsPersonalSource(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) (bool, error) {
	personal, _, err := SourceCapabilities(ctx, tx, nodeID)
	return personal, err
}

// SourceCapabilities reads both flags from the same health report. Older
// agents can still hold a single personal source but never a shared ticket.
func SourceCapabilities(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) (bool, bool, error) {
	if tx == nil || nodeID == uuid.Nil {
		return false, false, fmt.Errorf("read %s capability: %w", wire.PersonalSourceCapability, ErrPersonalSourceCapabilityUnknown)
	}
	row, err := sqlcgen.New(tx).NodePersonalSourceCapabilities(ctx, nodeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("read %s capability: %w", wire.PersonalSourceCapability, err)
	}
	personal := personalSourceCapability(row)
	return personal, personal && sourceCapability(row, "sharedSourceV1"), nil
}

func (s *store) facts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Facts, error) {
	rows, err := s.queries.NodeFacts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node facts: %w", err)
	}
	out := make(map[uuid.UUID]Facts, len(rows))
	for _, r := range rows {
		out[r.ID] = Facts{Deleted: r.Deleted, Engines: engines(r.Cores)}
	}
	return out, nil
}

func (s *store) linkStamps(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	rows, err := s.queries.NodeLinkStamps(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node link stamps: %w", err)
	}
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, r := range rows {
		out[r.ID] = r.LinkChangedAt
	}
	return out, nil
}

type presenceStore struct {
	queries *sqlcgen.Queries
	redis   *redis.Client
}

// NewPresence reads the nodes and what they said in Redis.
func NewPresence(pool *pgxpool.Pool, rdb *redis.Client) *Presence {
	return &Presence{store: &presenceStore{queries: sqlcgen.New(pool), redis: rdb}}
}

func (s *presenceStore) liveNodes(ctx context.Context) ([]LiveNode, error) {
	rows, err := s.queries.LiveNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("live nodes: %w", err)
	}
	out := make([]LiveNode, 0, len(rows))
	for _, r := range rows {
		out = append(out, LiveNode{ID: r.ID, Name: r.Name})
	}
	return out, nil
}

// lingering reads node:lingering:<id> (lingering.ts:26).
func (s *presenceStore) lingering(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		keys = append(keys, "node:lingering:"+id.String())
	}
	vals, err := s.redis.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("lingering: %w", err)
	}
	for i, v := range vals {
		if s, ok := v.(string); ok && s != "" {
			out[ids[i]] = s
		}
	}
	return out, nil
}

type resolverRow struct {
	id   uuid.UUID
	name string
	dns  []byte
}

func (s *store) resolvers(ctx context.Context) ([]resolverRow, error) {
	rows, err := s.queries.LiveNodeResolvers(ctx)
	if err != nil {
		return nil, fmt.Errorf("node resolvers: %w", err)
	}
	out := make([]resolverRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, resolverRow{id: r.ID, name: r.Name, dns: r.Dns})
	}
	return out, nil
}

func (s *store) geoFacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]byte, error) {
	rows, err := s.queries.NodeGeoFacts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node geo facts: %w", err)
	}
	out := make(map[uuid.UUID][]byte, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Geo
	}
	return out, nil
}

func (s *store) page(ctx context.Context, f NodeFilter) ([]NodeRow, int, error) {
	rows, err := s.queries.NodePage(ctx, sqlcgen.NodePageParams{
		Status: f.Status, RegionID: f.RegionID, PageOffset: httpjson.PrismaPageOffset(f.Page, f.Limit), PageLimit: int32(f.Limit),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("node page: %w", err)
	}
	total, err := s.queries.NodeCount(ctx, sqlcgen.NodeCountParams{Status: f.Status, RegionID: f.RegionID})
	if err != nil {
		return nil, 0, fmt.Errorf("node count: %w", err)
	}
	out := make([]NodeRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, NodeRow{
			ID: r.ID, Name: r.Name, Address: r.Address, Protocol: r.Protocol, CountryCode: r.CountryCode,
			Status: r.Status, LastStatusChange: r.LastStatusChange, LastStatusMessage: r.LastStatusMessage,
			CertNotAfter: r.CertNotAfter, CertFromHandshake: r.CertFromHandshake, CoreRestarts: r.CoreRestarts,
			CoreVersion: r.CoreVersion, ChainStatus: r.ChainStatus, ChainSentAt: r.ChainSentAt,
			ConsumptionMultiplierTenths: r.ConsumptionMultiplierTenths, RegionID: r.RegionID, MaxUsers: r.MaxUsers,
			Domain: r.Domain, Hardening: r.Hardening, WarpEnabled: r.WarpEnabled, SingboxEngine: r.SingboxEngine,
			IntendedEngines: r.IntendedEngines, DNS: r.Dns, Cores: r.Cores, CoreVersions: r.CoreVersions, Geo: r.Geo,
			HysteriaTLS: r.HysteriaTls, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		})
	}
	return out, int(total), nil
}

func (s *store) live(ctx context.Context, id uuid.UUID) (NodeRow, bool, error) {
	rows, err := s.queries.LiveNode(ctx, id)
	if err != nil {
		return NodeRow{}, false, fmt.Errorf("node: %w", err)
	}
	if len(rows) == 0 {
		return NodeRow{}, false, nil
	}
	r := rows[0]
	return NodeRow{
		ID: r.ID, Name: r.Name, Address: r.Address, Protocol: r.Protocol, CountryCode: r.CountryCode,
		Status: r.Status, LastStatusChange: r.LastStatusChange, LastStatusMessage: r.LastStatusMessage,
		CertNotAfter: r.CertNotAfter, CertFromHandshake: r.CertFromHandshake, CoreRestarts: r.CoreRestarts,
		CoreVersion: r.CoreVersion, ChainStatus: r.ChainStatus, ChainSentAt: r.ChainSentAt,
		ConsumptionMultiplierTenths: r.ConsumptionMultiplierTenths, RegionID: r.RegionID, MaxUsers: r.MaxUsers,
		Domain: r.Domain, Hardening: r.Hardening, WarpEnabled: r.WarpEnabled, SingboxEngine: r.SingboxEngine,
		IntendedEngines: r.IntendedEngines, DNS: r.Dns, Cores: r.Cores, CoreVersions: r.CoreVersions, Geo: r.Geo,
		HysteriaTLS: r.HysteriaTls, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, true, nil
}

func (s *store) chainSecret(ctx context.Context, id uuid.UUID) ([]byte, bool, error) {
	rows, err := s.queries.NodeChainSecret(ctx, id)
	if err != nil {
		return nil, false, fmt.Errorf("chain secret: %w", err)
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	return rows[0], true, nil
}

func (s *store) states(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]NodeState, error) {
	rows, err := s.queries.NodeStates(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("node states: %w", err)
	}
	out := make(map[uuid.UUID]NodeState, len(rows))
	for _, r := range rows {
		out[r.ID] = NodeState{Name: r.Name, Status: r.Status, ChainStatus: r.ChainStatus}
	}
	return out, nil
}

func (s *store) renderFacts(ctx context.Context, id uuid.UUID) (RenderFacts, bool, error) {
	rows, err := s.queries.RenderNode(ctx, id)
	if err != nil {
		return RenderFacts{}, false, fmt.Errorf("render node: %w", err)
	}
	if len(rows) == 0 {
		return RenderFacts{}, false, nil
	}
	r := rows[0]
	return RenderFacts{
		Address: r.Address, Domain: r.Domain, Status: r.Status, Deleted: r.Deleted, DNS: r.Dns,
		HysteriaTLS: r.HysteriaTls, Awg3Geometry: r.Awg3Geometry, WarpEnabled: r.WarpEnabled, WarpAccount: r.WarpAccount,
	}, true, nil
}

func (s *store) liveAddresses(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.queries.LiveAddresses(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("live addresses: %w", err)
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Address
	}
	return out, nil
}

// RecordInboundChain records whether an acknowledged push carried a chain.
func (n *Nodes) RecordInboundChain(ctx context.Context, node uuid.UUID, at *time.Time) error {
	if err := n.store.queries.RecordInboundChain(ctx, sqlcgen.RecordInboundChainParams{NodeID: node, SentAt: at}); err != nil {
		return fmt.Errorf("record acknowledged inbound chain: %w", err)
	}
	return nil
}

// NodeName locks a live node before binding changes or retirement.
func NodeName(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, error) {
	name, err := sqlcgen.New(tx).LockHostCreationNode(ctx, id)
	if err != nil {
		return "", fmt.Errorf("lock live node: %w", err)
	}
	return name, nil
}

func hostCreationFacts(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (coreFacts, error) {
	r, err := q.HostCreationNodeFacts(ctx, id)
	if err != nil {
		return coreFacts{}, fmt.Errorf("read host node facts: %w", err)
	}
	return readFacts(r.Name, r.Protocol, r.SingboxEngine, r.IntendedEngines, r.Cores, r.CoreVersions)
}

// CheckCore checks the core report when reusing or creating a binding identified by its triple.
func CheckCore(ctx context.Context, tx pgx.Tx, id uuid.UUID, protocol string, engine *string, awgProtocol *int) error {
	return checkReportedCore(ctx, tx, id, protocol, engine, awgProtocol, false)
}

// CheckAWG3DeviceCore requires an installed generation 3 module in addition
// to the agent capability used by the binding editor.
func CheckAWG3DeviceCore(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	generation := 3
	return checkReportedCore(ctx, tx, id, "amneziawg", nil, &generation, true)
}

func checkReportedCore(ctx context.Context, tx pgx.Tx, id uuid.UUID, protocol string, engine *string, awgProtocol *int, device3 bool) error {
	q := sqlcgen.New(tx)
	f, err := hostCreationFacts(ctx, q, id)
	if err != nil {
		return err
	}
	if device3 && !f.confirmedAWG3() {
		return refusal("AWG_PROTOCOL_MISMATCH", "The installed AWG generation is not confirmed.", f.name, map[string]any{})
	}
	return f.checkCore(protocol, effectiveHostEngine(protocol, engine), awgProtocol, func(engine string) (string, error) {
		s, e := q.HostCreationCoreRecommendation(ctx, engine)
		if e != nil {
			return "", fmt.Errorf("read node core recommendation: %w", e)
		}
		return s, nil
	})
}

// CheckRenderableCore checks the reported adapter set when creating a new binding.
func CheckRenderableCore(ctx context.Context, tx pgx.Tx, id uuid.UUID, protocol string, engine *string) error {
	f, err := hostCreationFacts(ctx, sqlcgen.New(tx), id)
	if err != nil {
		return err
	}
	return f.checkRenderable(effectiveHostEngine(protocol, engine))
}

// ReservedPortOwners returns reported core service owners, followed by chain service owners.
func ReservedPortOwners(ctx context.Context, tx pgx.Tx, id uuid.UUID, port int, transport string) ([]string, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("invalid service port")
	}
	owners, err := sqlcgen.New(tx).HostCreationReservedOwners(ctx, sqlcgen.HostCreationReservedOwnersParams{NodeID: id, Port: int32(port), Transport: transport})
	if err != nil {
		return nil, fmt.Errorf("read node service port owners: %w", err)
	}
	return owners, nil
}

// PollNodes snapshots every non-deleted, non-disabled node, including one whose last poll failed.
func (n *Nodes) PollNodes(ctx context.Context) ([]PollNode, error) {
	rows, err := n.store.queries.ListPollNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("list poll nodes: %w", err)
	}
	out := make([]PollNode, 0, len(rows))
	for _, r := range rows {
		out = append(out, mapPollNode(r))
	}
	return out, nil
}

// RecordPollHealth consumes the database row version even on an unchanged observation.
// A racing poll, address change or administrative disable makes the update a no-op.
// Keep the resulting transition and its durable job in the caller's transaction.
func RecordPollHealth(ctx context.Context, tx pgx.Tx, n PollNode, h *PollHealth, failure error, when time.Time) (bool, error) {
	if n.version == "" || when.IsZero() || (h == nil) == (failure == nil) {
		return false, errors.New("invalid node poll result")
	}
	p := sqlcgen.ApplyHealthPollParams{ID: n.ID, Address: n.Address, RowVersion: n.version, ObservedAt: when, Status: "unreachable"}
	if h == nil {
		msg := statusFailure(failure)
		p.Message = &msg
	} else {
		if !h.validate() {
			return false, ErrAgentUnconfirmed
		}
		p.Reachable = true
		p.Status = h.State(n.ChainExpected)
		p.Message = h.message(n.ChainExpected)
		raw, e := h.inventory()
		if e != nil {
			return false, e
		}
		p.Inventory, _ = updatedDocument(raw, n.oldCores, when, true, false)
		for _, a := range h.Cores {
			if a.Name == "xray" {
				if a.Version != "" && (n.coreVersion == nil || *n.coreVersion != a.Version) {
					p.CoreVersion = &a.Version
				}
				break
			}
		}
		if r := h.restart(); r != nil {
			p.Restarts, _ = updatedDocument(document(r), n.oldRestarts, when, true, true)
		}
		if h.Chain != nil {
			p.Chain = document(h.Chain)
		}
		p.Geo, p.ReplaceGeo = updatedDocument(document(h.Geo), n.oldGeo, when, false, false)
		if h.Policy != nil {
			p.Policy, _ = updatedDocument(document(h.Policy), n.oldPolicy, when, true, false)
		}
		p.Intended, p.Protocol, p.Singbox, p.ReplaceIntent = h.nextIntent(n)
		end, e := time.Parse(time.RFC3339Nano, h.CertNotAfter)
		fromTLS := e != nil
		if fromTLS {
			end = h.presentedUntil
		}
		if !end.IsZero() && (n.certEnd == nil || !end.Equal(*n.certEnd) || fromTLS != n.certFromHandshake) {
			p.CertEnd = &end
			p.Handshake = fromTLS
		}
		p.Changed = p.Inventory != nil || p.CoreVersion != nil || p.Restarts != nil || p.ReplaceGeo || p.Policy != nil || p.ReplaceIntent || p.CertEnd != nil || !samePollDocument(p.Chain, n.oldChain)
	}
	count, err := sqlcgen.New(tx).ApplyHealthPoll(ctx, p)
	if err != nil {
		return false, fmt.Errorf("store node health: %w", err)
	}
	return count == 1, nil
}

// PruneBootstrapTokens applies the scheduled retention window to node_bootstrap_tokens.
func PruneBootstrapTokens(ctx context.Context, db sqlcgen.DBTX, now time.Time) (int64, error) {
	cutoff := now.UTC().Truncate(time.Millisecond)
	n, err := sqlcgen.New(db).PruneBootstrapTokens(ctx, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_bootstrap_tokens: %w", err)
	}
	return n, nil
}

// MetricsTargets includes unknown and degraded nodes so fresh installations and
// reachable nodes with a failed core still report their host load.
func (n *Nodes) MetricsTargets(ctx context.Context) ([]MetricsTarget, error) {
	rows, e := n.store.queries.ListMetricsTargets(ctx)
	if e != nil {
		return nil, fmt.Errorf("list node metrics targets: %w", e)
	}
	out := make([]MetricsTarget, 0, len(rows))
	for _, r := range rows {
		out = append(out, MetricsTarget{ID: r.ID, Address: r.Address})
	}
	return out, nil
}

// CacheNodeMetrics writes a single Redis value with the same expiry read by dashboard Overview.
func CacheNodeMetrics(ctx context.Context, cache *redis.Client, id uuid.UUID, metrics HostMetrics) error {
	if cache == nil || id == uuid.Nil || !metrics.valid() {
		return errors.New("invalid node metrics sample or cache")
	}
	// Bound the Redis write as well if the scheduler does not supply a nearer deadline.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, e := json.Marshal(metrics)
	if e != nil {
		return errors.New("encode host metrics failed")
	}
	if e = cache.Set(ctx, "node:metrics:"+id.String(), data, time.Minute).Err(); e != nil {
		return errors.New("store node metrics failed")
	}
	return nil
}

func mapPollNode(r sqlcgen.ListPollNodesRow) PollNode {
	return PollNode{ID: r.ID, Address: r.Address, Status: r.Status, ChainExpected: r.ChainExpected, ConsumptionMultiplierTenths: r.ConsumptionMultiplierTenths, AppliedRevision: r.AppliedRevision, DesiredRevision: r.DesiredRevision, version: r.RowVersion, protocol: r.Protocol, singbox: r.SingboxEngine, intended: r.IntendedEngines, oldRestarts: r.CoreRestarts, oldCores: r.Cores, oldPolicy: r.PolicyDrawn, oldGeo: r.Geo, oldChain: r.ChainStatus, coreVersion: r.CoreVersion, certEnd: r.CertNotAfter, certFromHandshake: r.CertFromHandshake}
}

// PollNodeIDs returns only identifiers for health fan-out, including unreachable nodes.
func (n *Nodes) PollNodeIDs(ctx context.Context) ([]uuid.UUID, error) {
	ids, err := n.store.queries.ListPollNodeIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list health poll targets: %w", err)
	}
	return ids, nil
}

// PollNode reads and fences one health observation. Disabled and deleted nodes are ineligible.
func (n *Nodes) PollNode(ctx context.Context, id uuid.UUID) (PollNode, bool, error) {
	r, err := n.store.queries.GetPollNode(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PollNode{}, false, nil
	}
	if err != nil {
		return PollNode{}, false, fmt.Errorf("read health poll target: %w", err)
	}
	return mapPollNode(sqlcgen.ListPollNodesRow(r)), true, nil
}

// RetireLiveNode clears credentials on the node locked by NodeName.
func RetireLiveNode(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	count, err := sqlcgen.New(tx).RetireLiveNode(ctx, id)
	if err != nil {
		return fmt.Errorf("retire live node: %w", err)
	}
	if count != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

func LockAWGGeometry(ctx context.Context, tx pgx.Tx, id uuid.UUID) (bool, error) {
	missing, err := sqlcgen.New(tx).LockAWGGeometry(ctx, id)
	if err != nil {
		return false, fmt.Errorf("lock AWG geometry: %w", err)
	}
	return missing, nil
}

func InitializeAWGGeometry(ctx context.Context, tx pgx.Tx, id uuid.UUID, data []byte) error {
	if err := sqlcgen.New(tx).InitializeAWGGeometry(ctx, sqlcgen.InitializeAWGGeometryParams{ID: id, Geometry: data}); err != nil {
		return fmt.Errorf("initialize AWG geometry: %w", err)
	}
	return nil
}

func LockHysteriaTLS(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, bool, error) {
	row, err := sqlcgen.New(tx).LockHysteriaTLS(ctx, id)
	if err != nil {
		return "", false, fmt.Errorf("lock Hysteria material: %w", err)
	}
	return row.Address, row.Missing, nil
}

func SaveHysteriaTLS(ctx context.Context, tx pgx.Tx, id uuid.UUID, data []byte, rotate bool) error {
	if err := sqlcgen.New(tx).SaveHysteriaTLS(ctx, sqlcgen.SaveHysteriaTLSParams{ID: id, Material: data, Rotate: rotate}); err != nil {
		return fmt.Errorf("store Hysteria material: %w", err)
	}
	return nil
}

func RegisterNodeWarp(ctx context.Context, tx pgx.Tx, id uuid.UUID, account []byte) error {
	n, err := sqlcgen.New(tx).RegisterNodeWarp(ctx, sqlcgen.RegisterNodeWarpParams{ID: id, Account: account})
	if err != nil {
		return fmt.Errorf("register node WARP: %w", err)
	}
	if n == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func DisableNodeWarp(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	n, err := sqlcgen.New(tx).DisableNodeWarp(ctx, id)
	if err != nil {
		return fmt.Errorf("disable node WARP: %w", err)
	}
	if n == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (n *Nodes) PortInventory(ctx context.Context, id uuid.UUID) ([]byte, error) {
	cores, err := n.store.queries.NodePortInventory(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read node port inventory: %w", err)
	}
	return cores, nil
}

type SessionTarget struct {
	ID           uuid.UUID
	Name, Status string
}

func (n *Nodes) SessionTargets(ctx context.Context) ([]SessionTarget, error) {
	rows, err := n.store.queries.SessionTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read session targets: %w", err)
	}
	out := make([]SessionTarget, len(rows))
	for i, r := range rows {
		out[i] = SessionTarget(r)
	}
	return out, nil
}

func (n *Nodes) SessionTarget(ctx context.Context, id uuid.UUID) (SessionTarget, error) {
	row, err := n.store.queries.SessionTarget(ctx, id)
	if err != nil {
		return SessionTarget{}, fmt.Errorf("read session target: %w", err)
	}
	return SessionTarget(row), nil
}

type NodeEditState struct {
	Name, Address             string
	CoreRecipes, CoreVersions []byte
	IntendedEngines           []string
}

func LockNodeEdit(ctx context.Context, tx pgx.Tx, id uuid.UUID) (NodeEditState, error) {
	row, err := sqlcgen.New(tx).LockNodeEdit(ctx, id)
	if err != nil {
		return NodeEditState{}, fmt.Errorf("read node edit state: %w", err)
	}
	return NodeEditState(row), nil
}

func OtherNodeName(ctx context.Context, tx pgx.Tx, id uuid.UUID, name string) (bool, error) {
	found, err := sqlcgen.New(tx).OtherNodeName(ctx, sqlcgen.OtherNodeNameParams{ID: id, Name: name})
	if err != nil {
		return false, fmt.Errorf("look up node name: %w", err)
	}
	return found, nil
}

func OtherNodeAddress(ctx context.Context, tx pgx.Tx, id uuid.UUID, address string) (bool, error) {
	found, err := sqlcgen.New(tx).OtherNodeAddress(ctx, sqlcgen.OtherNodeAddressParams{ID: id, Address: address})
	if err != nil {
		return false, fmt.Errorf("look up node address: %w", err)
	}
	return found, nil
}

// NodeEdit preserves the distinction between an omitted field and an explicit reset.
type NodeEdit struct {
	Name, Address, CountryCode, Domain                             *string
	RegionID                                                       *uuid.UUID
	MaxUsers, Multiplier                                           *int32
	Hardening, DNS, CoreRecipes, CoreVersions                      []byte
	HasCountry, HasDomain, HasRegion, HasMax, HasHardening, HasDNS bool
	LinkChanged                                                    bool
}

func SaveNodeEdit(ctx context.Context, tx pgx.Tx, id uuid.UUID, p NodeEdit) error {
	q := sqlcgen.New(tx)
	if err := q.SaveNodeEdit(ctx, sqlcgen.SaveNodeEditParams{
		ID: id, Name: p.Name, Address: p.Address, CountryCode: p.CountryCode, Domain: p.Domain,
		RegionID: p.RegionID, MaxUsers: p.MaxUsers, Multiplier: p.Multiplier,
		HasCountry: p.HasCountry, HasDomain: p.HasDomain, HasRegion: p.HasRegion, HasMax: p.HasMax, HasHardening: p.HasHardening,
		Hardening: p.Hardening, CoreRecipes: p.CoreRecipes, CoreVersions: p.CoreVersions,
		LinkChanged: p.LinkChanged,
	}); err != nil {
		return fmt.Errorf("store node edit: %w", err)
	}
	if p.HasDNS {
		if err := q.SaveNodeDNS(ctx, sqlcgen.SaveNodeDNSParams{ID: id, Dns: p.DNS}); err != nil {
			return fmt.Errorf("store node DNS: %w", err)
		}
	}
	return nil
}

// LockCoreInstallTarget locks a live node row and distinguishes the refusal
// cases needed by the operator API. expectedAddress, when non-empty, fences a
// health response against an address change between the network probe and the
// write transaction.
func (n *Nodes) LockCoreInstallTarget(ctx context.Context, tx pgx.Tx, id uuid.UUID, expectedAddress string) (CoreInstallTarget, error) {
	row, err := sqlcgen.New(tx).LockCoreInstallTarget(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return CoreInstallTarget{}, ErrCoreInstallNodeNotFound
	}
	if err != nil {
		return CoreInstallTarget{}, fmt.Errorf("lock core install target: %w", err)
	}
	if row.Status == "disabled" {
		return CoreInstallTarget{}, ErrCoreInstallNodeDisabled
	}
	if expectedAddress != "" && row.Address != expectedAddress {
		return CoreInstallTarget{}, ErrCoreInstallNodeChanged
	}
	return CoreInstallTarget{ID: row.ID, Name: row.Name, Address: row.Address, Status: row.Status}, nil
}

// InitializeNodeChainSecret only initializes live nodes without existing material.
func InitializeNodeChainSecret(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, secret [32]byte) error {
	if err := sqlcgen.New(conn).EnsureNodeChainSecret(ctx, sqlcgen.EnsureNodeChainSecretParams{ID: node, Secret: secret[:]}); err != nil {
		return fmt.Errorf("initialize node chain secret: %w", err)
	}
	return nil
}
