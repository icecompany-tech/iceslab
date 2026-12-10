package nodepolicies

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies/sqlcgen"
)

// DBStore reads the old backend's tables.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore reads through the supplied pool or transaction.
func NewDBStore(db sqlcgen.DBTX) *DBStore { return &DBStore{queries: sqlcgen.New(db)} }

// Policies reads the table by name.
func (s *DBStore) Policies(ctx context.Context) ([]Row, error) {
	rows, err := s.queries.Policies(ctx)
	if err != nil {
		return nil, fmt.Errorf("policies: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row(r))
	}
	return out, nil
}

// PolicyByID reads one row, ErrNotFound when there is none.
func (s *DBStore) PolicyByID(ctx context.Context, id uuid.UUID) (Row, error) {
	r, err := s.queries.PolicyByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, ErrNoRow
	}
	if err != nil {
		return Row{}, fmt.Errorf("policy by id: %w", err)
	}
	return Row(r), nil
}

// Rules reads the rules of these policies in their order.
func (s *DBStore) Rules(ctx context.Context, policyIDs []uuid.UUID) ([]RuleRow, error) {
	rows, err := s.queries.Rules(ctx, policyIDs)
	if err != nil {
		return nil, fmt.Errorf("rules: %w", err)
	}
	out := make([]RuleRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, RuleRow{
			PolicyID: r.PolicyID,
			Rule: Rule{
				ID:       r.ID,
				Position: r.Position,
				Enabled:  r.Enabled,
				Match: Match{
					Domain:   orEmpty(r.MatchDomain),
					IP:       orEmpty(r.MatchIp),
					Port:     r.MatchPort,
					Protocol: orEmpty(r.MatchProtocol),
					Network:  r.MatchNetwork,
				},
				Action: Action{Kind: r.ActionKind, DirectionID: r.ActionDirectionID},
			},
			DirectionTag:     r.DirectionTag,
			DirectionCountry: r.DirectionCountry,
		})
	}
	return out, nil
}

// NodeCounts reads how many nodes run each policy, deleted ones too, as the old count does.
func (s *DBStore) NodeCounts(ctx context.Context, policyIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	rows, err := s.queries.NodeCounts(ctx, policyIDs)
	if err != nil {
		return nil, fmt.Errorf("node counts: %w", err)
	}
	out := make(map[uuid.UUID]int64, len(rows))
	for _, r := range rows {
		if r.PolicyID != nil {
			out[*r.PolicyID] = r.Nodes
		}
	}
	return out, nil
}

func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}
