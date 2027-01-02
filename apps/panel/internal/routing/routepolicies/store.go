package routepolicies

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routepolicies/sqlcgen"
)

// DBStore reads the old backend's table.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore reads through the supplied pool or transaction.
func NewDBStore(db sqlcgen.DBTX) *DBStore { return &DBStore{queries: sqlcgen.New(db)} }

// List reads the table in band order.
func (s *DBStore) List(ctx context.Context) ([]Policy, error) {
	rows, err := s.queries.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	out := make([]Policy, 0, len(rows))
	for _, r := range rows {
		out = append(out, Policy{
			ID:            r.ID,
			Name:          r.Name,
			Ordinal:       r.Ordinal,
			DirectDomains: orEmpty(r.DirectDomains),
			BlockDomains:  orEmpty(r.BlockDomains),
		})
	}
	return out, nil
}

// orEmpty: the columns may hold NULL, the answer is a list either way.
func orEmpty(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// Writer persists the policy and enqueues the affected entries in one transaction.
type Writer struct {
	pool  *pgxpool.Pool
	refs  edits.PolicyReferences
	queue edits.Queue
}

func NewWriter(pool *pgxpool.Pool, refs edits.PolicyReferences, queue edits.Queue) *Writer {
	return &Writer{pool: pool, refs: refs, queue: queue}
}

type edit struct {
	name                        *string
	ordinal                     *int32
	directDomains, blockDomains []string
}

func (w *Writer) changed(ctx context.Context, tx pgx.Tx) error {
	nodes, err := w.refs.LivePolicyEntries(ctx, tx)
	if err != nil {
		return fmt.Errorf("read policy entries: %w", err)
	}
	for _, node := range nodes {
		if w.queue == nil {
			return errors.New("policy push queue unavailable")
		}
		if err := w.queue.EnqueueInboundSync(ctx, tx, node); err != nil {
			return fmt.Errorf("enqueue policy push: %w", err)
		}
	}
	return nil
}
func clash(field, message string) error {
	r := &kernel.Refusal{Code: "CONFLICT", Message: message}
	if field != "" {
		r.Fields = map[string]any{"field": field}
	}
	return r
}
func policyWriteError(err error, in edit) error {
	var e *pgconn.PgError
	if errors.As(err, &e) && e.Code == "23505" {
		switch e.ConstraintName {
		case "route_policies_name_key":
			if in.name != nil {
				return clash("name", fmt.Sprintf("a policy named \"%s\" already exists", *in.name))
			}
		case "route_policies_ordinal_key":
			band := ""
			if in.ordinal != nil {
				band = strconv.Itoa(int(*in.ordinal))
			}
			return clash("ordinal", "policy band "+band+" was taken while saving, pick another or try again")
		}
	}
	return fmt.Errorf("write route policy: %w", err)
}
func missingPolicy(id string) error {
	return &kernel.Refusal{Code: "NOT_FOUND", Message: "policy " + id + " not found"}
}
func (w *Writer) save(ctx context.Context, id *uuid.UUID, rawID string, in edit) (Policy, error) {
	var row sqlcgen.RoutePolicy
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if id == nil {
			clashes, err := q.Clash(ctx, sqlcgen.ClashParams{Name: *in.name, Ordinal: in.ordinal})
			if err != nil {
				return fmt.Errorf("find policy conflict: %w", err)
			}
			if len(clashes) > 0 {
				if clashes[0].Name == *in.name {
					return clash("", fmt.Sprintf("a policy named \"%s\" already exists", *in.name))
				}
				return clash("", fmt.Sprintf("policy band %d is already taken by \"%s\"", clashes[0].Ordinal, clashes[0].Name))
			}
			band := in.ordinal
			if band == nil {
				free, err := q.FreeOrdinal(ctx)
				if err != nil {
					return fmt.Errorf("find free ordinal: %w", err)
				}
				if len(free) == 0 {
					return clash("", "no free policy band left: 254 policies already exist. Delete one before adding another.")
				}
				band = &free[0]
			}
			row, err = q.AddPolicy(ctx, sqlcgen.AddPolicyParams{Name: *in.name, Ordinal: *band, DirectDomains: orEmpty(in.directDomains), BlockDomains: orEmpty(in.blockDomains)})
			if err != nil {
				return policyWriteError(err, in)
			}
		} else {
			var err error
			row, err = q.LockPolicy(ctx, *id)
			if errors.Is(err, pgx.ErrNoRows) {
				return missingPolicy(rawID)
			}
			if err != nil {
				return fmt.Errorf("lock route policy: %w", err)
			}
			if in.name != nil || in.directDomains != nil || in.blockDomains != nil {
				row, err = q.ChangePolicy(ctx, sqlcgen.ChangePolicyParams{ID: *id, Name: in.name, DirectDomains: in.directDomains, BlockDomains: in.blockDomains})
				if err != nil {
					return policyWriteError(err, in)
				}
			}
		}
		return w.changed(ctx, tx)
	})
	if err != nil {
		return Policy{}, fmt.Errorf("save route policy: %w", err)
	}
	return Policy{ID: row.ID, Name: row.Name, Ordinal: row.Ordinal, DirectDomains: orEmpty(row.DirectDomains), BlockDomains: orEmpty(row.BlockDomains)}, nil
}
func (w *Writer) remove(ctx context.Context, id uuid.UUID, rawID string) error {
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		_, err := q.LockPolicy(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missingPolicy(rawID)
		}
		if err != nil {
			return fmt.Errorf("lock route policy: %w", err)
		}
		holders, err := w.refs.PolicyHolders(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("read policy holders: %w", err)
		}
		if len(holders) > 0 {
			list := make([]string, len(holders))
			for i, h := range holders {
				list[i] = "\"" + h.Name + "\""
			}
			return &kernel.Refusal{Code: "ROUTE_POLICY_IN_USE", Message: "this policy is the entry policy of " + strings.Join(list, ", ") + ": clear it there first", Fields: map[string]any{"cascades": holders}}
		}
		if err := q.DropPolicy(ctx, id); err != nil {
			return fmt.Errorf("delete route policy: %w", err)
		}
		return w.changed(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("delete route policy: %w", err)
	}
	return nil
}
