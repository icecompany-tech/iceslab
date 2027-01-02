package coreinstall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	rows, err := sqlcgen.New(s.db).ListNode(ctx, sqlcgen.ListNodeParams{NodeID: nodeID, RowLimit: limit})
	if err != nil {
		return nil, fmt.Errorf("list node core installations: %w", err)
	}
	out := make([]Record, 0, len(rows))
	for _, row := range rows {
		out = append(out, recordFromNodeRow(row))
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, nodeID, id uuid.UUID) (Record, bool, error) {
	row, err := sqlcgen.New(s.db).Get(ctx, sqlcgen.GetParams{InstallationID: id, NodeID: nodeID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, fmt.Errorf("read core installation: %w", err)
	}
	return Record{Operation: Operation{ID: row.ID.String(), Engine: row.Engine, ExpiresAt: row.ExpiresAt, Status: row.Status, Accepted: row.Accepted, Code: stringValue(row.Code)}, NodeID: row.NodeID, Intent: row.Intent, CurrentReachable: row.Reachable, CurrentVersion: row.Version, CurrentToolsVersion: row.ToolsVersion, NodeName: row.Name, NodeAddress: row.Address, NodeStatus: row.Status_2, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}, true, nil
}

// ListActive returns the oldest active rows first, matching the Fastify
// reconciler's bounded batch and stable tie-breaker.
func (s *Store) ListActive(ctx context.Context, limit int32) ([]Record, error) {
	if limit <= 0 || limit > 1000 {
		return nil, errors.New("invalid core installation batch size")
	}
	rows, err := sqlcgen.New(s.db).ListActive(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("list active core installations: %w", err)
	}
	out := make([]Record, 0, len(rows))
	for _, row := range rows {
		out = append(out, recordFromActiveRow(row))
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
	if p.Status == nil && p.Accepted == nil && p.Reachable == nil && p.Version == nil && p.ToolsVersion == nil && p.Code == nil {
		return false, nil
	}
	_, err := sqlcgen.New(s.db).ApplyPatch(ctx, applyPatchParams(id, status, accepted, p))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("apply core installation patch: %w", err)
	}
	return true, nil
}

func nullableStringPtr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func applyPatchParams(id uuid.UUID, status string, accepted bool, p *Patch) sqlcgen.ApplyPatchParams {
	params := sqlcgen.ApplyPatchParams{InstallationID: id, ExpectedStatus: status, ExpectedAccepted: accepted}
	if p.Status != nil {
		params.StatusSet, params.NewStatus = true, *p.Status
	}
	if p.Accepted != nil {
		params.AcceptedSet, params.NewAccepted = true, *p.Accepted
	}
	if p.Reachable != nil {
		params.ReachableSet, params.NewReachable = true, *p.Reachable
	}
	if p.Version != nil {
		params.VersionSet, params.NewVersion = true, nullableStringPtr(*p.Version)
	}
	if p.ToolsVersion != nil {
		params.ToolsVersionSet, params.NewToolsVersion = true, nullableStringPtr(*p.ToolsVersion)
	}
	if p.Code != nil {
		params.CodeSet, params.NewCode = true, nullableStringPtr(*p.Code)
	}
	return params
}

// ApplyTx is the transaction-bound form used when status changes must share a
// caller-owned effect transaction.
func ApplyTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, status string, accepted bool, p *Patch) (bool, error) {
	if p == nil {
		return false, nil
	}
	if p.Status == nil && p.Accepted == nil && p.Reachable == nil && p.Version == nil && p.ToolsVersion == nil && p.Code == nil {
		return false, nil
	}
	_, err := sqlcgen.New(tx).ApplyPatch(ctx, applyPatchParams(id, status, accepted, p))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("apply core installation patch: %w", err)
	}
	return true, nil
}

func recordFromNodeRow(row sqlcgen.ListNodeRow) Record {
	return Record{Operation: Operation{ID: row.ID.String(), Engine: row.Engine, ExpiresAt: row.ExpiresAt, Status: row.Status, Accepted: row.Accepted, Code: stringValue(row.Code)}, NodeID: row.NodeID, Intent: row.Intent, CurrentReachable: row.Reachable, CurrentVersion: row.Version, CurrentToolsVersion: row.ToolsVersion, NodeName: row.Name, NodeAddress: row.Address, NodeStatus: row.Status_2, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
}

func recordFromActiveRow(row sqlcgen.ListActiveRow) Record {
	return Record{Operation: Operation{ID: row.ID.String(), Engine: row.Engine, ExpiresAt: row.ExpiresAt, Status: row.Status, Accepted: row.Accepted, Code: stringValue(row.Code)}, NodeID: row.NodeID, Intent: row.Intent, Ticket: row.Ticket, CurrentReachable: row.Reachable, CurrentVersion: row.Version, CurrentToolsVersion: row.ToolsVersion, NodeName: row.Name, NodeAddress: row.Address, NodeStatus: row.Status_2, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// CreateBinary inserts a verified binary installation in one transaction.
// Repeating the same request ID returns the existing ticket; a different node
// or intent returns ErrInstallIDConflict. The caller is responsible for agent
// dispatch after commit.
func (s *Store) CreateBinary(ctx context.Context, nodes *fleet.Nodes, in BinaryCreateInput, resolver *corereleases.Store) (BinaryCreateResult, error) {
	if s == nil || s.db == nil || nodes == nil || resolver == nil || in.RequestID == uuid.Nil || in.NodeID == uuid.Nil || in.OperatorID == uuid.Nil || in.Engine == "" || in.Release == "" || in.Arch == "" {
		return BinaryCreateResult{}, errors.New("incomplete binary installation request")
	}
	intent, err := installationIntent(in, nil)
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("encode binary installation intent: %w", err)
	}
	var out BinaryCreateResult
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if existing, err := existingInstallation(ctx, tx, in, intent); err != nil || existing.Existing {
			out = existing
			return err
		}
		target, err := nodes.LockCoreInstallTarget(ctx, tx, in.NodeID, in.Address)
		if err != nil {
			return fmt.Errorf("lock core installation target: %w", err)
		}
		// A concurrent request on this node may have committed while we waited.
		if existing, err := existingInstallation(ctx, tx, in, intent); err != nil || existing.Existing {
			out = existing
			return err
		}
		if err := EnsureNodeAvailable(ctx, tx, target.ID); err != nil {
			return fmt.Errorf("check node availability: %w", err)
		}
		selection, err := resolver.ResolveInstallSelection(ctx, tx, in.Engine, in.Release, in.Arch)
		if err != nil {
			return fmt.Errorf("resolve installation release: %w", err)
		}
		issuedAt := in.IssuedAt
		ticket, expiresAt, err := buildBinaryTicket(in.RequestID, target.ID, in.Engine, in.Arch, selection, issuedAt)
		if err != nil {
			return err
		}
		if err := sqlcgen.New(tx).InsertInstallation(ctx, sqlcgen.InsertInstallationParams{ID: in.RequestID, NodeID: target.ID, OperatorID: in.OperatorID, Engine: in.Engine, Intent: intent, Ticket: ticket, ExpiresAt: expiresAt}); err != nil {
			return installationInsertError(err)
		}
		out = BinaryCreateResult{ID: in.RequestID, NodeID: target.ID, Engine: in.Engine, Status: Queued, Ticket: ticket, ExpiresAt: expiresAt, ExpectedVersion: selection.Version}
		return nil
	})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("create binary installation transaction: %w", err)
	}
	return out, nil
}

// CreateRecipe persists a validated immutable recipe ticket. Recipe artifacts
// are interpreted by the agent and therefore do not require a release asset.
func (s *Store) CreateRecipe(ctx context.Context, nodes *fleet.Nodes, in BinaryCreateInput, recipe json.RawMessage) (BinaryCreateResult, error) {
	if s == nil || s.db == nil || nodes == nil || len(recipe) == 0 || in.RequestID == uuid.Nil || in.NodeID == uuid.Nil || in.OperatorID == uuid.Nil || in.Engine == "" || in.Address == "" {
		return BinaryCreateResult{}, errors.New("incomplete recipe installation request")
	}
	intent, err := installationIntent(in, recipe)
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("encode recipe installation intent: %w", err)
	}
	var out BinaryCreateResult
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if existing, err := existingInstallation(ctx, tx, in, intent); err != nil || existing.Existing {
			out = existing
			return err
		}
		target, e := nodes.LockCoreInstallTarget(ctx, tx, in.NodeID, in.Address)
		if e != nil {
			return fmt.Errorf("lock recipe installation target: %w", e)
		}
		// A concurrent request on this node may have committed while we waited.
		if existing, err := existingInstallation(ctx, tx, in, intent); err != nil || existing.Existing {
			out = existing
			return err
		}
		if e = EnsureNodeAvailable(ctx, tx, target.ID); e != nil {
			return fmt.Errorf("check node availability: %w", e)
		}
		issued := in.IssuedAt.UTC()
		if issued.IsZero() {
			issued = time.Now().UTC()
		}
		expires := issued.Add(15 * time.Minute)
		body, e := json.Marshal(map[string]any{"purpose": "iceslab.core-install.v1", "id": in.RequestID, "nodeId": target.ID, "engine": in.Engine, "arch": in.Arch, "issuedAt": issued, "expiresAt": expires, "recipe": json.RawMessage(recipe)})
		if e != nil {
			return fmt.Errorf("encode recipe installation ticket: %w", e)
		}
		ticket := base64.RawURLEncoding.EncodeToString(body)
		if e = sqlcgen.New(tx).InsertInstallation(ctx, sqlcgen.InsertInstallationParams{ID: in.RequestID, NodeID: target.ID, OperatorID: in.OperatorID, Engine: in.Engine, Intent: intent, Ticket: ticket, ExpiresAt: expires}); e != nil {
			return installationInsertError(e)
		}
		out = BinaryCreateResult{ID: in.RequestID, NodeID: target.ID, Engine: in.Engine, Status: Queued, Ticket: ticket, ExpiresAt: expires}
		return nil
	})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("create recipe installation transaction: %w", err)
	}
	return out, nil
}

// Replay returns the current record of an accepted request without contacting
// the agent. The caller must already have authorized writes to the node.
func (s *Store) Replay(ctx context.Context, in BinaryCreateInput, recipe json.RawMessage) (Record, bool, error) {
	if s == nil || s.db == nil || in.RequestID == uuid.Nil || in.NodeID == uuid.Nil || in.OperatorID == uuid.Nil {
		return Record{}, false, errors.New("incomplete core installation replay")
	}
	intent, err := installationIntent(in, recipe)
	if err != nil {
		return Record{}, false, err
	}
	if _, found, err := findRequest(ctx, sqlcgen.New(s.db), in, intent); err != nil || !found {
		return Record{}, false, err
	}
	record, found, err := s.Get(ctx, in.NodeID, in.RequestID)
	if err == nil && !found {
		return Record{}, false, fleet.ErrCoreInstallNodeNotFound
	}
	return record, found, err
}

func installationIntent(in BinaryCreateInput, recipe json.RawMessage) (json.RawMessage, error) {
	intent := map[string]any{"engine": in.Engine}
	if len(recipe) != 0 {
		intent["recipe"] = recipe
	} else {
		intent["release"] = in.Release
	}
	raw, err := json.Marshal(intent)
	if err != nil {
		return nil, fmt.Errorf("encode core installation intent: %w", err)
	}
	return raw, nil
}

func existingInstallation(ctx context.Context, tx pgx.Tx, in BinaryCreateInput, intent json.RawMessage) (BinaryCreateResult, error) {
	q := sqlcgen.New(tx)
	row, found, err := findRequest(ctx, q, in, intent)
	if err != nil || !found {
		return BinaryCreateResult{}, err
	}
	ticket, err := q.ExistingTicket(ctx, in.RequestID)
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("read core installation ticket: %w", err)
	}
	return BinaryCreateResult{
		ID: row.ID, NodeID: row.NodeID, Engine: row.Engine, Status: row.Status,
		Ticket: ticket.Ticket, ExpiresAt: ticket.ExpiresAt, Existing: true,
	}, nil
}

func findRequest(ctx context.Context, q *sqlcgen.Queries, in BinaryCreateInput, intent json.RawMessage) (sqlcgen.FindRequestRow, bool, error) {
	row, err := q.FindRequest(ctx, sqlcgen.FindRequestParams{RequestID: in.RequestID, Intent: intent})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlcgen.FindRequestRow{}, false, nil
	}
	if err != nil {
		return sqlcgen.FindRequestRow{}, false, fmt.Errorf("read core installation request: %w", err)
	}
	if row.NodeID != in.NodeID || row.OperatorID != in.OperatorID || row.Engine != in.Engine || !row.IntentMatches {
		return sqlcgen.FindRequestRow{}, false, ErrInstallIDConflict
	}
	return row, true, nil
}

func installationInsertError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		switch pgErr.ConstraintName {
		case "node_core_installations_pkey":
			return ErrInstallIDConflict
		case "node_core_installations_one_active":
			return ErrInstallBusy
		}
	}
	return fmt.Errorf("insert core installation: %w", err)
}

// EnsureNodeAvailable serializes active installations per node. The caller
// must already hold the node row lock, so this check is race-free.
func EnsureNodeAvailable(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) error {
	busy, err := sqlcgen.New(tx).EnsureNodeAvailable(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("check active core installation: %w", err)
	}
	if busy {
		return ErrInstallBusy
	}
	return nil
}
