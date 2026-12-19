package nodepolicies

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

type Audit struct {
	Action                  string
	ID                      *uuid.UUID
	Label, Outcome, Refusal string
	Detail                  []byte
}
type Effects interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
	RecordNodePolicyAudit(context.Context, pgx.Tx, Audit) error
}
type writeDB interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}
type Writer struct {
	db      writeDB
	effects Effects
}

func NewWriter(db writeDB, effects Effects) *Writer { return &Writer{db: db, effects: effects} }

// LockPolicyForAttach serializes a node-policy edit with an attachment. Callers
// take this lock before the node row lock, matching Writer's lock order.
func LockPolicyForAttach(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := sqlcgen.New(tx).LockPolicyForAttach(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("lock node policy for attach: %w", kernel.Refuse("NOT_FOUND", "node policy not found"))
	} else if err != nil {
		return fmt.Errorf("lock node policy for attach: %w", err)
	}
	return nil
}

type FitFailure struct {
	ActionKind string
	LegCount   int64
}

// PolicyFitForNode checks the candidate node while both policy and node locks
// are held. It deliberately returns only the first deterministic refusal.
func PolicyFitForNode(ctx context.Context, tx pgx.Tx, policyID, nodeID uuid.UUID) (*FitFailure, error) {
	rows, err := sqlcgen.New(tx).PolicyFitForNode(ctx, sqlcgen.PolicyFitForNodeParams{PolicyID: policyID, NodeID: nodeID})
	if err != nil {
		return nil, fmt.Errorf("check policy fit: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &FitFailure{ActionKind: rows[0].ActionKind, LegCount: rows[0].LegCount}, nil
}

type edit struct {
	name        *string
	describe    bool
	description *string
	rules       *[]Rule
	directions  map[uuid.UUID]string
}

func (w *Writer) write(ctx context.Context, id *uuid.UUID, raw string, in edit, remove bool) (Policy, error) {
	if w.effects == nil {
		return Policy{}, errors.New("node policy effects not configured")
	}
	var out Policy
	var a Audit
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		var target uuid.UUID
		var assigned []sqlcgen.LockAssignedNodesRow
		if id == nil {
			if in.name == nil {
				return errors.New("missing policy name")
			}
			a = Audit{Action: "nodePolicy.create", Label: *in.name}
		} else {
			target = *id
			name, err := q.LockPolicy(ctx, target)
			if errors.Is(err, pgx.ErrNoRows) {
				return kernel.Refuse("NOT_FOUND", fmt.Sprintf("Node policy %s not found", raw))
			}
			if err != nil {
				return fmt.Errorf("lock node policy: %w", err)
			}
			a = Audit{Action: "nodePolicy.update", ID: id, Label: name}
			if remove {
				a.Action = "nodePolicy.delete"
			}
			assigned, err = q.LockAssignedNodes(ctx, target)
			if err != nil {
				return fmt.Errorf("lock assigned nodes: %w", err)
			}
		}
		if in.rules != nil && !remove {
			ids := make([]uuid.UUID, 0)
			for _, r := range *in.rules {
				if d := r.Action.DirectionID; d != nil {
					ids = append(ids, *d)
				}
			}
			if len(ids) > 0 {
				found, err := q.LockPolicyDirections(ctx, ids)
				if err != nil {
					return fmt.Errorf("read rule directions: %w", err)
				}
				exists := make(map[uuid.UUID]bool, len(found))
				for _, d := range found {
					exists[d] = true
				}
				for _, d := range ids {
					if !exists[d] {
						return kernel.Refuse("DIRECTION_NOT_FOUND", fmt.Sprintf("Cascade direction %s not found", in.directions[d]))
					}
				}
			}
		}
		if id == nil {
			created, err := q.InsertPolicy(ctx, sqlcgen.InsertPolicyParams{Name: *in.name, Description: in.description})
			if err != nil {
				return policyWriteError(err, in.name)
			}
			target = created
		} else if !remove && (in.name != nil || in.describe) {
			if err := q.EditPolicy(ctx, sqlcgen.EditPolicyParams{ID: target, Name: in.name, Description: in.description, SetDescription: in.describe}); err != nil {
				return policyWriteError(err, in.name)
			}
		}
		if in.rules != nil && !remove {
			if id != nil {
				if err := q.ClearPolicyRules(ctx, target); err != nil {
					return fmt.Errorf("clear policy rules: %w", err)
				}
			}
			for i, r := range *in.rules {
				if err := q.AddPolicyRule(ctx, sqlcgen.AddPolicyRuleParams{PolicyID: target, Position: int32(i), Enabled: r.Enabled, Domains: orEmpty(r.Match.Domain), Ips: orEmpty(r.Match.IP), Port: r.Match.Port, Protocols: orEmpty(r.Match.Protocol), Network: r.Match.Network, ActionKind: r.Action.Kind, DirectionID: r.Action.DirectionID}); err != nil {
					return fmt.Errorf("insert policy rule: %w", err)
				}
			}
		}
		if !remove && len(assigned) > 0 {
			bad, err := q.PolicyFitFailures(ctx, target)
			if err != nil {
				return fmt.Errorf("check policy availability: %w", err)
			}
			if len(bad) > 0 {
				b := bad[0]
				reason := "it has a rule routing into WARP, and WARP egress is not enabled on this node"
				if b.ActionKind == "cascade" {
					reason = "it has a rule going out through a cascade direction this node does not dial"
					if b.LegCount > 1 {
						reason = fmt.Sprintf("it has a rule going out through a cascade direction this node reaches by %d links; a policy rule names one outbound, so pooled directions are not supported yet", b.LegCount)
					}
				}
				return kernel.Refuse("POLICY_DOES_NOT_FIT_NODE", fmt.Sprintf("Node %q cannot run this policy: %s", b.NodeName, reason))
			}
		}
		var err error
		out, err = New(NewDBStore(tx)).Get(ctx, target)
		if err != nil {
			return fmt.Errorf("read policy result: %w", err)
		}
		if remove {
			if err := q.DeletePolicy(ctx, target); err != nil {
				return fmt.Errorf("delete policy: %w", err)
			}
		}
		for _, node := range assigned {
			if !node.Removed {
				if err := w.effects.EnqueueInboundSync(ctx, tx, node.ID); err != nil {
					return fmt.Errorf("queue node policy: %w", err)
				}
			}
		}
		success := a
		success.ID = &target
		success.Outcome = "ok"
		success.Detail = []byte(fmt.Sprintf("{\"rules\":%d,\"nodes\":%d}", len(out.Rules), len(assigned)))
		if err := w.effects.RecordNodePolicyAudit(ctx, tx, success); err != nil {
			return fmt.Errorf("record node policy: %w", err)
		}
		return nil
	})
	if err == nil {
		return out, nil
	}
	if a.Action != "" {
		a.Outcome = "failed"
		if ref := (*kernel.Refusal)(nil); errors.As(err, &ref) {
			a.Outcome = "refused"
			a.Refusal = ref.Code
		}
		if auditErr := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{}, func(tx pgx.Tx) error { return w.effects.RecordNodePolicyAudit(ctx, tx, a) }); auditErr != nil {
			return Policy{}, fmt.Errorf("record unsuccessful node policy operation: %w", auditErr)
		}
	}
	return Policy{}, fmt.Errorf("write node policy: %w", err)
}
func policyWriteError(err error, name *string) error {
	var p *pgconn.PgError
	if errors.As(err, &p) && p.Code == "23505" && p.ConstraintName == "node_policies_name_key" {
		n := ""
		if name != nil {
			n = *name
		}
		return fmt.Errorf("policy name conflict: %w", kernel.Refuse("CONFLICT", fmt.Sprintf("A node policy named \"%s\" already exists", n)))
	}
	return fmt.Errorf("save node policy: %w", err)
}
