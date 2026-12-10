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
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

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
		seen := make(map[string]bool, len(found))
		for _, id := range found {
			seen[id.String()] = true
		}
		for _, id := range raw {
			if !seen[id] {
				return nil, &missingHost{id}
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
	// Fastify commits before its case-sensitive response lookup. A valid mixed-case
	// UUID consequently changes priority, then yields the ordinary internal error.
	for i, id := range ids {
		if raw[i] != id.String() {
			return nil, errors.New("host response lookup failed")
		}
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
