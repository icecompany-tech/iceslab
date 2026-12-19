package srr

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/srr/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type Store struct {
	pool *pgxpool.Pool
	q    *sqlcgen.Queries
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool, q: sqlcgen.New(pool)} }

type rule struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Pattern   string    `json:"uaPattern"`
	Format    string    `json:"format"`
	Priority  int32     `json:"priority"`
	Enabled   bool      `json:"enabled"`
	Template  *string   `json:"templateName"`
	CreatedAt string    `json:"createdAt"`
	UpdatedAt string    `json:"updatedAt"`
}

type edit struct {
	name, pattern, format, template *string
	priority                        *int32
	enabled                         *bool
	setTemplate                     bool
}

func publicRule(r sqlcgen.SubscriptionResponseRule) rule {
	return rule{r.ID, r.Name, r.UaPattern, r.Format, r.Priority, r.Enabled, r.TemplateName, httpjson.ISO(r.CreatedAt), httpjson.ISO(r.UpdatedAt)}
}

func (s *Store) list(ctx context.Context) ([]rule, error) {
	rows, err := s.q.ListRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list subscription rules: %w", err)
	}
	out := make([]rule, 0, len(rows))
	for _, r := range rows {
		out = append(out, publicRule(r))
	}
	return out, nil
}

func checkTemplate(ctx context.Context, q *sqlcgen.Queries, format string, name *string) error {
	if name == nil {
		return nil
	}
	kind := mirror.RuleTemplateType(format)
	if kind == "" {
		return &kernel.Refusal{Code: "SRR_TEMPLATE_NOT_FOR_FORMAT", Message: "the " + format + " format takes no template; templates frame mihomo, clash, stash, clash-legacy, singbox, xrayjson and xrayjson-array", Fields: map[string]any{"field": "templateName"}}
	}
	if *name == "Default" {
		return nil
	}
	found, err := q.HasTemplate(ctx, sqlcgen.HasTemplateParams{Type: kind, Name: *name})
	if err != nil {
		return fmt.Errorf("find subscription template: %w", err)
	}
	if !found {
		quoted, err := httpjson.Marshal(*name)
		if err != nil {
			return fmt.Errorf("quote template name: %w", err)
		}
		return &kernel.Refusal{Code: "SRR_TEMPLATE_NOT_FOUND", Message: "no " + kind + " template named " + string(quoted), Fields: map[string]any{"field": "templateName"}}
	}
	return nil
}

func saveError(err error, name *string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return &kernel.Refusal{Code: "NOT_FOUND", Message: "Rule not found"}
	}
	var constraint *pgconn.PgError
	if errors.As(err, &constraint) && constraint.Code == "23505" && constraint.ConstraintName == "subscription_response_rules_name_key" {
		if name != nil {
			return &kernel.Refusal{Code: "CONFLICT", Message: "Rule named \"" + *name + "\" already exists"}
		}
		return &kernel.Refusal{Code: "CONFLICT", Message: "Rule with that name already exists"}
	}
	return fmt.Errorf("persist subscription rule: %w", err)
}

func (s *Store) save(ctx context.Context, id *uuid.UUID, in edit) (rule, error) {
	var row sqlcgen.SubscriptionResponseRule
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		var err error
		if id == nil {
			if err = checkTemplate(ctx, q, *in.format, in.template); err != nil {
				return err
			}
			row, err = q.CreateRule(ctx, sqlcgen.CreateRuleParams{Name: *in.name, UaPattern: *in.pattern, Format: *in.format, Priority: *in.priority, Enabled: *in.enabled, TemplateName: in.template})
			if err != nil {
				return saveError(err, in.name)
			}
			return nil
		}
		// Take the writer's table lock before a row lock, in the same order as reorder.
		if err = q.LockForRuleEdit(ctx); err != nil {
			return fmt.Errorf("lock rule edit: %w", err)
		}
		row, err = q.LockRule(ctx, *id)
		if err != nil {
			return saveError(err, nil)
		}
		if in == (edit{}) {
			return nil
		}
		if in.setTemplate || in.format != nil {
			format, template := row.Format, row.TemplateName
			if in.format != nil {
				format = *in.format
			}
			if in.setTemplate {
				template = in.template
			}
			if err = checkTemplate(ctx, q, format, template); err != nil {
				return err
			}
		}
		row, err = q.UpdateRule(ctx, sqlcgen.UpdateRuleParams{ID: *id, Name: in.name, UaPattern: in.pattern, Format: in.format, Priority: in.priority, Enabled: in.enabled, TemplateName: in.template, ChangeTemplate: in.setTemplate})
		if err != nil {
			return saveError(err, nil)
		}
		return nil
	})
	if err != nil {
		return rule{}, fmt.Errorf("save subscription rule: %w", err)
	}
	return publicRule(row), nil
}

func (s *Store) remove(ctx context.Context, id uuid.UUID) error {
	if _, err := s.q.DeleteRule(ctx, id); err != nil {
		return saveError(err, nil)
	}
	return nil
}

type ruleOrder struct {
	Error string      `json:"error,omitempty"`
	IDs   []uuid.UUID `json:"ids"`
}

const highestPriority = 10000

func (s *Store) reorder(ctx context.Context, expected, ids []uuid.UUID) (ruleOrder, error) {
	var result ruleOrder
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if err := q.LockOrder(ctx); err != nil {
			return fmt.Errorf("lock rule order: %w", err)
		}
		rows, err := q.ListRules(ctx)
		if err != nil {
			return fmt.Errorf("read rule order: %w", err)
		}
		current := make([]uuid.UUID, len(rows))
		for i, r := range rows {
			current[i] = r.ID
		}
		result.IDs = current
		if slices.Equal(current, ids) {
			return nil
		}
		if !slices.Equal(current, expected) {
			result.Error = "SRR_ORDER_CONFLICT"
			return nil
		}
		for i := len(rows) - 1; i >= 0; i-- {
			if rows[i].UaPattern != ".*" && rows[i].UaPattern != "^.*$" {
				break
			}
			if rows[i].ID != ids[i] {
				result.Error = "SRR_FALLBACK_LAST"
				return nil
			}
		}
		priorities := make([]int32, len(rows))
		previous := int32(-1)
		for i, r := range rows {
			previous = min(int32(highestPriority-(len(rows)-1-i)), max(previous+1, r.Priority))
			priorities[i] = previous
		}
		if err = q.ApplyOrder(ctx, sqlcgen.ApplyOrderParams{Ids: ids, Priorities: priorities}); err != nil {
			return fmt.Errorf("write rule order: %w", err)
		}
		result.IDs = ids
		return nil
	})
	if err != nil {
		return ruleOrder{}, fmt.Errorf("reorder subscription rules: %w", err)
	}
	return result, nil
}
