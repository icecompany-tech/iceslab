package bindings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	hostsqlc "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func checkXHTTPBinding(protocol string, raw []byte, overrides map[string]any) error {
	if protocol != "xray" {
		return nil
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return errors.New("invalid stored profile configuration")
	}
	if err := hostcreate.CheckXHTTP(protocol, cfg, overrides); err != nil {
		return fmt.Errorf("validate XHTTP binding: %w", err)
	}
	return nil
}

// DBStore reads the module's tables.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore wraps the pool.
func NewDBStore(pool *pgxpool.Pool) *DBStore { return &DBStore{queries: sqlcgen.New(pool)} }

// Bindings reads the bindings, by node and port, filtered when asked.
func (s *DBStore) Bindings(ctx context.Context, nodeID, profileID *uuid.UUID) ([]Row, error) {
	rows, err := s.queries.Bindings(ctx, sqlcgen.BindingsParams{NodeID: nodeID, ProfileID: profileID})
	if err != nil {
		return nil, fmt.Errorf("bindings: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		row, err := toRow(sqlcgen.BindingByIDRow(r))
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

// BindingByID reads one binding.
func (s *DBStore) BindingByID(ctx context.Context, id uuid.UUID) (Row, error) {
	r, err := s.queries.BindingByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNoRow
	}
	if err != nil {
		return Row{}, fmt.Errorf("binding by id: %w", err)
	}
	return toRow(r)
}

// PortsOnNode reads the ports the node's bindings listen on.
func (s *DBStore) PortsOnNode(ctx context.Context, nodeID uuid.UUID) ([]int32, error) {
	ports, err := s.queries.PortsOnNode(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("ports on node: %w", err)
	}
	return ports, nil
}

func toRow(r sqlcgen.BindingByIDRow) (Row, error) {
	var overrides any
	if len(r.Overrides) > 0 {
		if err := json.Unmarshal(r.Overrides, &overrides); err != nil {
			return Row{}, fmt.Errorf("overrides of %s: %w", r.ID, err)
		}
	}
	return Row{
		ID: r.ID, ProfileID: r.ProfileID, NodeID: r.NodeID, Port: r.Port, Transport: r.Transport,
		PublicHost: r.PublicHost, PublicPort: r.PublicPort, Overrides: overrides, Enabled: r.Enabled,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Protocol: r.Protocol, Engine: r.Engine,
	}, nil
}

// HostOrder writes Catalog-owned host priorities.
type HostOrder struct{ pool *pgxpool.Pool }

func NewHostOrder(pool *pgxpool.Pool) *HostOrder { return &HostOrder{pool: pool} }

// reorder locks overlapping lists in the same order. Only the requested rows
// change. RETURNING captures the response before any competing writer can run.
func (s *HostOrder) reorder(ctx context.Context, ids []uuid.UUID, raw []string) ([]orderedHost, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin host order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlcgen.New(tx)
	found, err := q.LockReorderHosts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("lock host order: %w", err)
	}
	if len(found) != len(ids) {
		seen := make(map[uuid.UUID]bool, len(found))
		for _, id := range found {
			seen[id] = true
		}
		for i, id := range ids {
			if !seen[id] {
				return nil, &missingHost{raw[i]}
			}
		}
		return nil, &missingHost{"?"}
	}
	rows, err := q.ReorderCatalogHosts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("write host order: %w", err)
	}
	if len(rows) != len(ids) {
		return nil, errors.New("incomplete host order")
	}
	out := make([]orderedHost, len(rows))
	for _, h := range rows {
		if h.Priority < 0 || int(h.Priority) >= len(ids) || ids[h.Priority] != h.ID {
			return nil, errors.New("unexpected host order")
		}
		out[h.Priority] = orderedHostOf(h)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit host order: %w", err)
	}
	return out, nil
}
func orderedHostOf(h sqlcgen.Host) orderedHost {
	if h.Alpn == nil {
		h.Alpn = []string{}
	}
	if h.DisableForFormats == nil {
		h.DisableForFormats = []string{}
	}
	return orderedHost{
		ID: h.ID, BindingID: h.BindingID, Remark: h.Remark, Priority: h.Priority, Enabled: h.Enabled,
		AddressOverride: h.AddressOverride, PortOverride: h.PortOverride, SniOverride: h.SniOverride,
		HostHeaderOverride: h.HostHeaderOverride, PathOverride: h.PathOverride, FingerprintOverride: h.FingerprintOverride,
		Alpn: h.Alpn, AllowInsecure: h.AllowInsecure, SecurityLayer: h.SecurityLayer, DisableForFormats: h.DisableForFormats,
		ServerDescription: h.ServerDescription, IsHidden: h.IsHidden, CreatedAt: httpjson.ISO(h.CreatedAt), UpdatedAt: httpjson.ISO(h.UpdatedAt),
	}
}

type CreateDependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, hostcreate.CoreProfile, int32, string) error
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

type CreateWriter struct {
	pool *pgxpool.Pool
	deps CreateDependencies
}

func NewCreateWriter(pool *pgxpool.Pool, deps CreateDependencies) *CreateWriter {
	return &CreateWriter{pool: pool, deps: deps}
}

func (w *CreateWriter) Create(ctx context.Context, in CreateInput) (Binding, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return Binding{}, errors.New("binding creation is not configured")
	}
	var out Binding
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		profile, err := q.CreateProfile(ctx, in.ProfileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProfileNotFound
		}
		if err != nil {
			return fmt.Errorf("read profile: %w", err)
		}
		nodeName, found, err := w.deps.NodeName(ctx, tx, in.NodeID)
		if err != nil {
			return fmt.Errorf("read node: %w", err)
		}
		if !found {
			return ErrNodeNotFound
		}
		transport := bindingTransport(profile.Protocol, profile.Config, in.Overrides)
		if owner, err := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: in.NodeID, Port: in.Port, Transport: transport}); err == nil {
			return &PortConflict{Port: in.Port, Transport: transport, Name: owner}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check binding port: %w", err)
		}
		core := hostcreate.CoreProfile{Protocol: profile.Protocol, Engine: profile.Engine}
		if profile.AwgProtocol != nil {
			v := int(*profile.AwgProtocol)
			core.AWGProtocol = &v
		}
		if err := w.deps.CheckNewBinding(ctx, tx, in.NodeID, nodeName, core, in.Port, transport); err != nil {
			return fmt.Errorf("check binding: %w", err)
		}
		if err := checkXHTTPBinding(profile.Protocol, profile.Config, in.Overrides); err != nil {
			return fmt.Errorf("check binding socket options: %w", err)
		}
		mergedConfig, err := mergedProfileConfig(profile.Config, in.Overrides)
		if err != nil {
			return err
		}
		held, err := hostsqlc.New(tx).OccupiedAdapters(ctx, hostsqlc.OccupiedAdaptersParams{NodeID: in.NodeID, Protocol: profile.Protocol})
		if err != nil {
			return fmt.Errorf("read occupied adapters: %w", err)
		}
		if err := hostcreate.CatalogGates(nodeName, in.ProfileID, hostsqlc.HostProfileRow{Protocol: profile.Protocol, Config: mergedConfig, Engine: profile.Engine, AwgProtocol: profile.AwgProtocol}, held); err != nil {
			return fmt.Errorf("check adapter gate: %w", err)
		}
		overrides := []byte("null")
		if in.Overrides != nil {
			overrides, err = json.Marshal(in.Overrides)
			if err != nil {
				return fmt.Errorf("encode overrides: %w", err)
			}
		}
		publicPort := in.PublicPort
		if publicPort != nil && *publicPort == in.Port {
			publicPort = nil
		}
		id, err := q.InsertBinding(ctx, sqlcgen.InsertBindingParams{ProfileID: in.ProfileID, NodeID: in.NodeID, Port: in.Port, PublicHost: in.PublicHost, PublicPort: publicPort, Overrides: overrides, Transport: transport, Enabled: in.Enabled})
		if errors.Is(err, pgx.ErrNoRows) {
			owner, e := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: in.NodeID, Port: in.Port, Transport: transport})
			if e == nil {
				return &PortConflict{Port: in.Port, Transport: transport, Name: owner}
			}
			return fmt.Errorf("insert binding conflict: %w", err)
		}
		if err != nil {
			return fmt.Errorf("insert binding: %w", err)
		}
		if err := q.InsertDefaultHost(ctx, id); err != nil {
			return fmt.Errorf("insert default host: %w", err)
		}
		if err := w.deps.EnqueueInboundSync(ctx, tx, in.NodeID); err != nil {
			return fmt.Errorf("enqueue binding sync: %w", err)
		}
		row, err := q.BindingByID(ctx, id)
		if err != nil {
			return fmt.Errorf("read created binding: %w", err)
		}
		stored, err := toRow(sqlcgen.BindingByIDRow(row))
		if err != nil {
			return err
		}
		out = toBinding(stored, fleet.Facts{})
		return nil
	})
	if err != nil {
		if refusal := hostcreate.DedicatedNodeBindingRefusal(err); refusal != nil {
			return Binding{}, fmt.Errorf("dedicated node binding: %w", refusal)
		}
		if refusal := hostcreate.AWGPortListenerRefusal(err); refusal != nil {
			return Binding{}, fmt.Errorf("binding listener: %w", refusal)
		}
		return Binding{}, fmt.Errorf("create binding: %w", err)
	}
	return out, nil
}

// DeleteEffects contains the mandatory side effect of removing a binding.
// It runs in the same transaction as the row delete.
type DeleteEffects interface {
	EnqueueBindingDeleted(context.Context, pgx.Tx, uuid.UUID, uuid.UUID, uuid.UUID) error
}

// DeleteWriter removes a binding and schedules the affected node for sync.
type DeleteWriter struct {
	pool    *pgxpool.Pool
	effects DeleteEffects
}

func NewDeleteWriter(pool *pgxpool.Pool, effects DeleteEffects) *DeleteWriter {
	return &DeleteWriter{pool: pool, effects: effects}
}

func (w *DeleteWriter) Delete(ctx context.Context, id uuid.UUID) error {
	if w == nil || w.pool == nil || w.effects == nil {
		return errors.New("binding deletion is not configured")
	}
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := catalog.CheckBindingRemoval(ctx, tx, id); err != nil {
			return fmt.Errorf("check binding host selections: %w", err)
		}
		row, err := sqlcgen.New(tx).DeleteBinding(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("delete binding row: %w", err)
		}
		if err := w.effects.EnqueueBindingDeleted(ctx, tx, row.ID, row.ProfileID, row.NodeID); err != nil {
			return fmt.Errorf("schedule binding deletion: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete binding: %w", err)
	}
	return nil
}

// UpdateDependencies are the checks and durable side effect shared with host
// creation. Every callback receives the same transaction as the binding update.
type UpdateDependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckHostMovePort(context.Context, pgx.Tx, uuid.UUID, string, int32, string) error
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

type UpdateWriter struct {
	pool *pgxpool.Pool
	deps UpdateDependencies
}

func NewUpdateWriter(pool *pgxpool.Pool, deps UpdateDependencies) *UpdateWriter {
	return &UpdateWriter{pool: pool, deps: deps}
}

func (w *UpdateWriter) Update(ctx context.Context, id uuid.UUID, in UpdateInput) (Binding, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return Binding{}, errors.New("binding update is not configured")
	}
	var out Binding
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		existing, err := q.BindingForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("read binding for update: %w", err)
		}
		nodeName, found, err := w.deps.NodeName(ctx, tx, existing.NodeID)
		if err != nil {
			return fmt.Errorf("read node: %w", err)
		}
		if !found {
			return ErrNodeNotFound
		}
		nextPort := existing.Port
		if in.Port != nil {
			nextPort = *in.Port
		}
		nextOverrides, err := existingOverrides(existing.Overrides)
		if err != nil {
			return err
		}
		if in.OverridesSet {
			nextOverrides = in.Overrides
		}
		transport := bindingTransport(existing.Protocol, existing.Config, nextOverrides)
		if nextPort != existing.Port || transport != existing.Transport {
			owner, e := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: existing.NodeID, Port: nextPort, Transport: transport})
			if e == nil {
				return &PortConflict{Port: nextPort, Transport: transport, Name: owner}
			}
			if !errors.Is(e, pgx.ErrNoRows) {
				return fmt.Errorf("check binding port: %w", e)
			}
		}
		if in.OverridesSet || in.Enabled == nil || *in.Enabled {
			if err := checkXHTTPBinding(existing.Protocol, existing.Config, nextOverrides); err != nil {
				return fmt.Errorf("check binding socket options: %w", err)
			}
		}
		mergedConfig, err := mergedProfileConfig(existing.Config, nextOverrides)
		if err != nil {
			return err
		}
		if err := hostcreate.CheckSingboxXrayFamilyWithOverrides(existing.Protocol, existing.Engine, mergedConfig, nextOverrides); err != nil {
			return fmt.Errorf("check binding config: %w", err)
		}
		if nextPort != existing.Port || transport != existing.Transport {
			if err := w.deps.CheckHostMovePort(ctx, tx, existing.NodeID, nodeName, nextPort, transport); err != nil {
				return fmt.Errorf("check destination port: %w", err)
			}
		}
		if in.OverridesSet && existing.Protocol == "mieru" {
			oldConfig := map[string]any{}
			if err := json.Unmarshal(existing.Config, &oldConfig); err != nil {
				return errors.New("invalid stored profile configuration")
			}
			nextConfig := map[string]any{}
			if err := json.Unmarshal(mergedConfig, &nextConfig); err != nil {
				return errors.New("invalid merged profile configuration")
			}
			oldAWG, nextAWG := existing.AwgProtocol, existing.AwgProtocol
			if err := hostcreate.CheckEditedSlot(ctx, tx, existing.NodeID, nodeName, existing.ID, nextOverrides,
				hostcreate.EditedAdapter{ID: existing.ProfileID, Protocol: existing.Protocol, Engine: existing.Engine, AWG: oldAWG, Config: oldConfig},
				hostcreate.EditedAdapter{ID: existing.ProfileID, Protocol: existing.Protocol, Engine: existing.Engine, AWG: nextAWG, Config: nextConfig}); err != nil {
				return fmt.Errorf("check adapter gate: %w", err)
			}
		}
		publicHost := existing.PublicHost
		if in.PublicHostSet {
			publicHost = in.PublicHost
		}
		publicPort := existing.PublicPort
		if in.PublicPortSet {
			publicPort = in.PublicPort
		} else if nextPort != existing.Port && existing.PublicPort != nil && *existing.PublicPort == existing.Port {
			publicPort = nil
		}
		if publicPort != nil && *publicPort == nextPort {
			publicPort = nil
		}
		overrides := existing.Overrides
		if in.OverridesSet {
			overrides = []byte("null")
			if in.Overrides != nil {
				overrides, err = json.Marshal(in.Overrides)
				if err != nil {
					return fmt.Errorf("encode overrides: %w", err)
				}
			}
		}
		enabled := existing.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		linkChanged := nextPort != existing.Port || transport != existing.Transport || !sameStringPtr(existing.PublicHost, publicHost) || !sameIntPtr(existing.PublicPort, publicPort) || !sameJSON(existing.Overrides, overrides) || enabled != existing.Enabled
		if _, err := q.UpdateBinding(ctx, sqlcgen.UpdateBindingParams{ID: id, PortSet: in.Port != nil, Port: nextPort, PublicHostSet: in.PublicHostSet, PublicHost: publicHost, PublicPortSet: in.PublicPortSet || (nextPort != existing.Port && existing.PublicPort != nil && *existing.PublicPort == existing.Port), PublicPort: publicPort, OverridesSet: in.OverridesSet, Overrides: overrides, Transport: transport, EnabledSet: in.Enabled != nil, Enabled: enabled, LinkChanged: linkChanged}); err != nil {
			return fmt.Errorf("update binding row: %w", err)
		}
		if err := w.deps.EnqueueInboundSync(ctx, tx, existing.NodeID); err != nil {
			return fmt.Errorf("enqueue binding sync: %w", err)
		}
		row, err := q.BindingByID(ctx, id)
		if err != nil {
			return fmt.Errorf("read updated binding: %w", err)
		}
		stored, err := toRow(row)
		if err != nil {
			return err
		}
		out = toBinding(stored, fleet.Facts{})
		return nil
	})
	if err != nil {
		if refusal := hostcreate.DedicatedNodeBindingRefusal(err); refusal != nil {
			return Binding{}, fmt.Errorf("dedicated node binding: %w", refusal)
		}
		if refusal := hostcreate.AWGPortListenerRefusal(err); refusal != nil {
			return Binding{}, fmt.Errorf("binding listener: %w", refusal)
		}
		return Binding{}, fmt.Errorf("update binding: %w", err)
	}
	return out, nil
}
