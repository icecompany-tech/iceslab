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
