package namedoutbounds

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/namedoutbounds/sqlcgen"
)

// DBStore reads the module's table.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore wraps the pool.
func NewDBStore(db sqlcgen.DBTX) *DBStore { return &DBStore{queries: sqlcgen.New(db)} }

// List reads the table by name.
func (s *DBStore) List(ctx context.Context) ([]Outbound, error) {
	rows, err := s.queries.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	out := make([]Outbound, 0, len(rows))
	for _, r := range rows {
		o, err := toOutbound(sqlcgen.NamedOutbound(r))
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// ByID reads one row.
func (s *DBStore) ByID(ctx context.Context, id uuid.UUID) (Outbound, error) {
	r, err := s.queries.ByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Outbound{}, errNoRow
	}
	if err != nil {
		return Outbound{}, fmt.Errorf("by id: %w", err)
	}
	return toOutbound(sqlcgen.NamedOutbound(r))
}

// Writer saves an outbound and its dependent full-push jobs together.
type Writer struct {
	pool  *pgxpool.Pool
	refs  edits.OutboundReferences
	queue edits.Queue
}

func NewWriter(pool *pgxpool.Pool, refs edits.OutboundReferences, queue edits.Queue) *Writer {
	return &Writer{pool: pool, refs: refs, queue: queue}
}

type public struct {
	ID          uuid.UUID         `json:"id"`
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	CountryCode *string           `json:"countryCode"`
	Config      any               `json:"config"`
	UsedBy      []edits.Direction `json:"usedBy"`
	CreatedAt   string            `json:"createdAt"`
	UpdatedAt   string            `json:"updatedAt"`
}

func nameConflict(name string) error {
	return &kernel.Refusal{Code: "NAMED_OUTBOUND_NAME_TAKEN", Message: "A named outbound \"" + name + "\" already exists", Fields: map[string]any{"name": name}}
}
func missing(raw string) error {
	return &kernel.Refusal{Code: "NOT_FOUND", Message: "Named outbound " + raw + " not found"}
}
func (w *Writer) save(ctx context.Context, id *uuid.UUID, raw string, in edit) (public, error) {
	var out public
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if id == nil {
			if _, err := parseConfig(*in.kind, in.config, in.configKeys, true); err != nil {
				return err
			}
		}
		q := sqlcgen.New(tx)
		var row sqlcgen.NamedOutbound
		var err error
		used := []edits.Direction{}
		if id != nil {
			row, err = q.LockOutbound(ctx, *id)
			if errors.Is(err, pgx.ErrNoRows) {
				return missing(raw)
			}
			if err != nil {
				return fmt.Errorf("lock named outbound: %w", err)
			}
			used, err = w.refs.OutboundDirections(ctx, tx, *id)
			if err != nil {
				return fmt.Errorf("read outbound use: %w", err)
			}
		}
		if in.name != nil {
			taken, err := q.HasName(ctx, sqlcgen.HasNameParams{Name: *in.name, ExceptID: id})
			if err != nil {
				return fmt.Errorf("check named outbound name: %w", err)
			}
			if taken {
				return nameConflict(*in.name)
			}
		}
		var blob []byte
		var kind *string
		if in.config != nil {
			kind = in.kind
			if kind == nil {
				kind = &row.Type
			}
			if len(used) > 0 && *kind != "socks" && *kind != "vless" {
				return &kernel.Refusal{Code: "NAMED_OUTBOUND_TYPE_NOT_FOR_DIRECTION", Message: fmt.Sprintf("A cascade direction goes out through vless or socks, not %s, and %d direction(s) stand on this outbound.", *kind, len(used)), Fields: map[string]any{"type": *kind, "usedBy": used}}
			}
			if id != nil && kernel.RestrictedReply(ctx) && *kind == row.Type {
				if _, sent := in.config["password"]; !sent {
					var stored any
					if err := json.Unmarshal(row.Config, &stored); err != nil {
						return fmt.Errorf("read stored outbound config: %w", err)
					}
					if object, ok := stored.(map[string]any); ok {
						if secret, found := object["password"]; found {
							in.config = maps.Clone(in.config)
							in.config["password"] = secret
							in.configKeys = append(slices.Clone(in.configKeys), "password")
						}
					}
				}
			}
			config, err := parseConfig(*kind, in.config, in.configKeys, id == nil)
			if err != nil {
				return err
			}
			blob, err = json.Marshal(config)
			if err != nil {
				return fmt.Errorf("serialize outbound config: %w", err)
			}
		}
		if id == nil {
			row, err = q.AddOutbound(ctx, sqlcgen.AddOutboundParams{Name: *in.name, Type: *kind, CountryCode: in.country, Config: blob})
		} else if in.name != nil || in.setCountry || in.config != nil {
			row, err = q.ChangeOutbound(ctx, sqlcgen.ChangeOutboundParams{ID: *id, Name: in.name, Type: kind, Config: blob, SetCountry: in.setCountry, CountryCode: in.country})
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "named_outbounds_name_key" && in.name != nil {
			return nameConflict(*in.name)
		}
		if err != nil {
			return fmt.Errorf("persist named outbound: %w", err)
		}
		if id != nil && len(used) > 0 {
			nodes, err := w.refs.OutboundRedrawNodes(ctx, tx, *id)
			if err != nil {
				return fmt.Errorf("find outbound nodes: %w", err)
			}
			for _, node := range nodes {
				if w.queue == nil {
					return errors.New("outbound push queue unavailable")
				}
				if err := w.queue.EnqueueInboundSync(ctx, tx, node); err != nil {
					return fmt.Errorf("enqueue outbound push: %w", err)
				}
			}
		}
		dto, err := toOutbound(row)
		if err != nil {
			return err
		}
		out = public{ID: dto.ID, Name: dto.Name, Type: dto.Type, CountryCode: dto.CountryCode, Config: ConfigForReader(dto.Config, kernel.RestrictedReply(ctx)), UsedBy: used, CreatedAt: httpjson.ISO(dto.CreatedAt), UpdatedAt: httpjson.ISO(dto.UpdatedAt)}
		return nil
	})
	if err != nil {
		return public{}, fmt.Errorf("save named outbound: %w", err)
	}
	return out, nil
}
func (w *Writer) remove(ctx context.Context, id uuid.UUID, raw string) error {
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		_, err := q.LockOutbound(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing(raw)
		}
		if err != nil {
			return fmt.Errorf("lock named outbound: %w", err)
		}
		used, err := w.refs.OutboundDirections(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("read outbound directions: %w", err)
		}
		if len(used) > 0 {
			parts := make([]string, len(used))
			for i, u := range used {
				parts[i] = fmt.Sprintf("direction %d of cascade \"%s\"", u.DirectionTag, u.CascadeName)
			}
			return &kernel.Refusal{Code: "NAMED_OUTBOUND_IN_USE", Message: "The outbound is the way out of " + strings.Join(parts, ", ") + ". Move those directions off it first.", Fields: map[string]any{"usedBy": used}}
		}
		if err := q.DropOutbound(ctx, id); err != nil {
			return fmt.Errorf("drop named outbound: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete named outbound: %w", err)
	}
	return nil
}

// Prisma decodes JSON numbers to binary64. JSON.stringify serializes infinity
// as null and both signs of zero as 0. A stored null has separate DTO semantics.
func prismaNumbers(value any) any {
	switch x := value.(type) {
	case json.Number:
		n, _ := x.Float64() // the JSON decoder already validated the literal
		if math.IsInf(n, 0) {
			return json.RawMessage("null")
		}
		if n == 0 {
			return float64(0)
		}
		return n
	case []any:
		for i := range x {
			x[i] = prismaNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = prismaNumbers(x[k])
		}
	}
	return value
}

func toOutbound(r sqlcgen.NamedOutbound) (Outbound, error) {
	// Decode numeric literals separately so overflowing JSON numbers can follow
	// the Prisma/JavaScript read path instead of failing the entire request.
	decoder := json.NewDecoder(bytes.NewReader(r.Config))
	decoder.UseNumber()
	var config any
	if err := decoder.Decode(&config); err != nil {
		return Outbound{}, fmt.Errorf("config of %s: %w", r.ID, err)
	}
	return Outbound{ID: r.ID, Name: r.Name, Type: r.Type, CountryCode: r.CountryCode, Config: prismaNumbers(config), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}, nil
}
