package coreinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Record is the installation row together with the live node target needed by
// the reconciler. Deleted nodes are deliberately excluded by ListActive.
type Record struct {
	Operation
	NodeID              uuid.UUID
	Intent              json.RawMessage
	Ticket              string
	NodeName            string
	NodeAddress         string
	NodeStatus          string
	CurrentReachable    *bool
	CurrentVersion      *string
	CurrentToolsVersion *string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type Store struct{ db *pgxpool.Pool }

func NewStore(db *pgxpool.Pool) *Store { return &Store{db: db} }

func (s *Store) ListNode(ctx context.Context, nodeID uuid.UUID, limit int32) ([]Record, error) {
	if limit <= 0 || limit > 100 {
		return nil, errors.New("invalid core installation history size")
	}
	rows, err := s.db.Query(ctx, `SELECT i.id,i.node_id,i.engine,i.intent,i.expires_at,i.status,i.accepted,i.reachable,i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at FROM node_core_installations i JOIN nodes n ON n.id=i.node_id WHERE i.node_id=$1 AND n.deleted_at IS NULL ORDER BY i.created_at DESC,i.id DESC LIMIT $2`, nodeID, limit)
	if err != nil {
		return nil, fmt.Errorf("list node core installations: %w", err)
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.ID, &r.NodeID, &r.Engine, &r.Intent, &r.ExpiresAt, &r.Status, &r.Accepted, &r.CurrentReachable, &r.CurrentVersion, &r.CurrentToolsVersion, &r.Code, &r.NodeName, &r.NodeAddress, &r.NodeStatus, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan node core installation: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate node core installations: %w", err)
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, nodeID, id uuid.UUID) (Record, bool, error) {
	var r Record
	err := s.db.QueryRow(ctx, `SELECT i.id,i.node_id,i.engine,i.intent,i.expires_at,i.status,i.accepted,i.reachable,i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at FROM node_core_installations i JOIN nodes n ON n.id=i.node_id WHERE i.id=$1 AND i.node_id=$2 AND n.deleted_at IS NULL`, id, nodeID).Scan(&r.ID, &r.NodeID, &r.Engine, &r.Intent, &r.ExpiresAt, &r.Status, &r.Accepted, &r.CurrentReachable, &r.CurrentVersion, &r.CurrentToolsVersion, &r.Code, &r.NodeName, &r.NodeAddress, &r.NodeStatus, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read core installation: %w", err)
	}
	return r, true, nil
}

// ListActive returns the oldest active rows first, matching the Fastify
// reconciler's bounded batch and stable tie-breaker.
func (s *Store) ListActive(ctx context.Context, limit int32) ([]Record, error) {
	if limit <= 0 || limit > 1000 {
		return nil, errors.New("invalid core installation batch size")
	}
	rows, err := s.db.Query(ctx, `
SELECT i.id,i.node_id,i.engine,i.intent,i.ticket,i.expires_at,i.status,i.accepted,i.reachable,
       i.version,i.tools_version,i.code,n.name,n.address,n.status,i.created_at,i.updated_at
FROM node_core_installations i
JOIN nodes n ON n.id=i.node_id
WHERE i.status IN ('queued','running') AND n.deleted_at IS NULL
ORDER BY i.updated_at ASC,i.id ASC
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list active core installations: %w", err)
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.ID, &r.NodeID, &r.Engine, &r.Intent, &r.Ticket, &r.ExpiresAt, &r.Status, &r.Accepted, &r.CurrentReachable, &r.CurrentVersion, &r.CurrentToolsVersion, &r.Code, &r.NodeName, &r.NodeAddress, &r.NodeStatus, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan active core installation: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active core installations: %w", err)
	}
	return out, nil
}

// Apply atomically applies a state-machine patch only if the row still has the
// status and accepted values read by the caller. A false result means another
// poll won the race; callers must not retry the stale patch blindly.
func (s *Store) Apply(ctx context.Context, id uuid.UUID, status string, accepted bool, p *Patch) (bool, error) {
	if p == nil {
		return false, nil
	}
	sets := make([]string, 0, 6)
	args := []any{}
	add := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, fmt.Sprintf("%s=$%d", column, len(args)))
	}
	if p.Status != nil {
		add("status", *p.Status)
	}
	if p.Accepted != nil {
		add("accepted", *p.Accepted)
	}
	if p.Reachable != nil {
		add("reachable", *p.Reachable)
	}
	if p.Version != nil {
		add("version", nullableString(*p.Version))
	}
	if p.ToolsVersion != nil {
		add("tools_version", nullableString(*p.ToolsVersion))
	}
	if p.Code != nil {
		add("code", nullableString(*p.Code))
	}
	if len(sets) == 0 {
		return false, nil
	}
	args = append(args, id, status, accepted)
	query := "UPDATE node_core_installations SET " + strings.Join(sets, ",") + ",updated_at=now() WHERE id=$" + fmt.Sprint(len(args)-2) + " AND status=$" + fmt.Sprint(len(args)-1) + " AND accepted=$" + fmt.Sprint(len(args))
	tag, err := s.db.Exec(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("apply core installation patch: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// ApplyTx is the transaction-bound form used when status changes must share a
// caller-owned effect transaction.
func ApplyTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, status string, accepted bool, p *Patch) (bool, error) {
	if p == nil {
		return false, nil
	}
	sets := make([]string, 0, 6)
	args := []any{}
	add := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, fmt.Sprintf("%s=$%d", column, len(args)))
	}
	if p.Status != nil {
		add("status", *p.Status)
	}
	if p.Accepted != nil {
		add("accepted", *p.Accepted)
	}
	if p.Reachable != nil {
		add("reachable", *p.Reachable)
	}
	if p.Version != nil {
		add("version", nullableString(*p.Version))
	}
	if p.ToolsVersion != nil {
		add("tools_version", nullableString(*p.ToolsVersion))
	}
	if p.Code != nil {
		add("code", nullableString(*p.Code))
	}
	if len(sets) == 0 {
		return false, nil
	}
	args = append(args, id, status, accepted)
	query := "UPDATE node_core_installations SET " + strings.Join(sets, ",") + ",updated_at=now() WHERE id=$" + fmt.Sprint(len(args)-2) + " AND status=$" + fmt.Sprint(len(args)-1) + " AND accepted=$" + fmt.Sprint(len(args))
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("apply core installation patch: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
