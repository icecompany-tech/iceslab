// Package profilecreate writes profiles and their initial operator revision.
package profilecreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Effects shares the profile transaction with the owners of squad links and events.
type Effects interface {
	AttachToAll(context.Context, pgx.Tx, uuid.UUID) error
	EnqueueProfileCreated(context.Context, pgx.Tx, uuid.UUID) error
}
type Writer struct {
	pool    *pgxpool.Pool
	effects Effects
}

func NewWriter(pool *pgxpool.Pool, effects Effects) *Writer { return &Writer{pool, effects} }

type Metadata struct{ ActorType, ActorName, Source *string }
type NameTaken struct{ Name string }

func (e *NameTaken) Error() string { return fmt.Sprintf("Profile name \"%s\" already in use", e.Name) }

type Profile struct {
	ID              uuid.UUID       `json:"id"`
	Name            string          `json:"name"`
	Protocol        string          `json:"protocol"`
	Engine          *string         `json:"engine"`
	EffectiveEngine string          `json:"effectiveEngine"`
	Description     *string         `json:"description"`
	Config          json.RawMessage `json:"config"`
	Enabled         bool            `json:"enabled"`
	AwgProtocol     *int16          `json:"awgProtocol"`
	BindingCount    int             `json:"bindingCount"`
	UserCount       int             `json:"userCount"`
	CreatedAt       string          `json:"createdAt"`
	UpdatedAt       string          `json:"updatedAt"`
}

// Create accepts the parsed operator request. A failed mandatory effect rolls back the profile.
func (w *Writer) Create(ctx context.Context, in profileinput.Create, meta Metadata) (Profile, error) {
	var zero Profile
	if w == nil || w.pool == nil || w.effects == nil {
		return zero, errors.New("profile creation is not configured")
	}
	tx, err := w.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return zero, errors.New("begin profile creation failed")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlcgen.New(tx)
	exists, err := q.ProfileNameTaken(ctx, in.Name)
	if err != nil {
		return zero, errors.New("check profile name failed")
	}
	if exists {
		return zero, &NameTaken{in.Name}
	}
	raw, err := json.Marshal(in.Config)
	if err != nil {
		return zero, errors.New("invalid profile config")
	}
	cfg, err := prepare(in.Protocol, raw)
	if err != nil {
		return zero, err
	}
	config, err := json.Marshal(cfg)
	if err != nil {
		return zero, errors.New("encode profile config failed")
	}
	p := Profile{Name: in.Name, Protocol: in.Protocol, Engine: in.Engine, Description: in.Description, Config: config, Enabled: in.Enabled, EffectiveEngine: catalog.EffectiveEngine(in.Protocol, in.Engine)}
	if in.Protocol == "amneziawg" && in.AwgProtocol != nil {
		switch *in.AwgProtocol {
		case 1, 3:
			v := int16(*in.AwgProtocol)
			p.AwgProtocol = &v
		default:
			return zero, errors.New("invalid AmneziaWG generation")
		}
	}
	row, err := q.InsertProfile(ctx, sqlcgen.InsertProfileParams{Name: p.Name, Protocol: p.Protocol, Engine: p.Engine, Description: p.Description, Enabled: p.Enabled, Config: config, AwgProtocol: p.AwgProtocol})
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "profiles_name_key" {
			return zero, &NameTaken{in.Name}
		}
		return zero, errors.New("insert profile failed")
	}
	if err = w.effects.AttachToAll(ctx, tx, row.ID); err != nil {
		return zero, errors.New("attach profile to All failed")
	}
	doc, err := json.Marshal(map[string]any{"name": p.Name, "engine": p.Engine, "description": p.Description, "awgProtocol": p.AwgProtocol, "enabled": p.Enabled, "config": operatorConfig(p.Protocol, cfg)})
	if err != nil {
		return zero, errors.New("encode profile revision failed")
	}
	source := in.RevisionSource
	if meta.Source != nil {
		source = meta.Source
	}
	if source != nil && !member("form console recipe import", *source) {
		source = nil
	}
	err = q.InsertCreatedRevision(ctx, sqlcgen.InsertCreatedRevisionParams{ProfileID: row.ID, CreatedAt: row.UpdatedAt, ActorType: meta.ActorType, ActorName: meta.ActorName, Source: source, Document: doc})
	if err != nil {
		return zero, errors.New("insert profile revision failed")
	}
	if err = w.effects.EnqueueProfileCreated(ctx, tx, row.ID); err != nil {
		return zero, errors.New("enqueue profile creation failed")
	}
	if err = tx.Commit(ctx); err != nil {
		return zero, errors.New("commit profile creation failed")
	}
	p.ID = row.ID
	p.CreatedAt = httpjson.ISO(row.CreatedAt)
	p.UpdatedAt = httpjson.ISO(row.UpdatedAt)
	return p, nil
}

// DeleteEffects are the durable per-node effects required after a profile is
// removed. They run in the same transaction as the profile delete.
type DeleteEffects interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

// DeleteWriter removes a profile and schedules every affected node for an
// inbound rebuild before the transaction can commit.
type DeleteWriter struct {
	pool    *pgxpool.Pool
	effects DeleteEffects
}

func NewDeleteWriter(pool *pgxpool.Pool, effects DeleteEffects) *DeleteWriter {
	return &DeleteWriter{pool: pool, effects: effects}
}

var ErrProfileNotFound = errors.New("profile not found")

func (w *DeleteWriter) Delete(ctx context.Context, id uuid.UUID) error {
	if w == nil || w.pool == nil || w.effects == nil {
		return errors.New("profile deletion is not configured")
	}
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockProfile(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrProfileNotFound
		} else if err != nil {
			return fmt.Errorf("lock profile: %w", err)
		}
		if err := catalog.CheckProfileRemoval(ctx, tx, id); err != nil {
			return fmt.Errorf("check profile host selections: %w", err)
		}
		nodes, err := q.ProfileBindingNodes(ctx, id)
		if err != nil {
			return fmt.Errorf("read profile bindings: %w", err)
		}
		if _, err = q.DeleteProfile(ctx, id); err != nil {
			return fmt.Errorf("delete profile: %w", err)
		}
		for _, node := range nodes {
			if err = w.effects.EnqueueInboundSync(ctx, tx, node); err != nil {
				return fmt.Errorf("enqueue profile deletion sync: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete profile: %w", err)
	}
	return nil
}
