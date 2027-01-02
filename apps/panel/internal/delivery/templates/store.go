package templates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// The active document, history head and check badge must describe the same edit.
func read[T any](ctx context.Context, s *Store, fn func(*sqlcgen.Queries) (T, error)) (T, error) {
	var out T
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		v, e := fn(sqlcgen.New(tx))
		out = v
		return e
	})
	if err != nil {
		var zero T
		return zero, fmt.Errorf("read template snapshot: %w", err)
	}
	return out, nil
}
func revNumber(head int32, doc, prior Document) int64 {
	if head == 0 {
		return 1
	}
	n := int64(head)
	if doc != prior {
		n++
	}
	return n
}
func document(t Template) Document { return Document{t.Name, t.Body, t.IsBuiltIn} }
func revisionDoc(r sqlcgen.SubscriptionTemplateRevision) Document {
	return Document{r.Name, r.Body, r.IsBuiltIn}
}
func (s *Store) List(ctx context.Context) ([]Template, error) {
	return read(ctx, s, func(q *sqlcgen.Queries) ([]Template, error) {
		rows, e := q.ListTemplateRows(ctx)
		if e != nil {
			return nil, fmt.Errorf("list active templates: %w", e)
		}
		latest, e := q.ListTemplateHeads(ctx)
		if e != nil {
			return nil, fmt.Errorf("list template heads: %w", e)
		}
		badges, e := q.ListTemplateCheckBadges(ctx)
		if e != nil {
			return nil, fmt.Errorf("list template checks: %w", e)
		}
		heads := make(map[string]sqlcgen.ListTemplateHeadsRow, len(latest))
		for _, h := range latest {
			heads[h.TemplateID.String()] = h
		}
		type key struct{ typ, hash string }
		checks := make(map[key]*Check, len(badges))
		for _, b := range badges {
			checks[key{b.Type, b.BodyHash}] = &Check{OK: b.Ok}
		}
		decorate := func(t Template) Template {
			h := heads[t.ID]
			t.CurrentRevision = revNumber(h.Revision, document(t), Document{h.Name, h.Body, h.IsBuiltIn})
			digest := sha256.Sum256([]byte(t.Body))
			t.LastCheck = checks[key{t.Type, hex.EncodeToString(digest[:])}]
			return t
		}
		normal := map[string][]Template{}
		edited := map[string]Template{}
		for _, r := range rows {
			t := Template{ID: r.ID.String(), Type: r.Type, Name: r.Name, Body: r.Body, UpdatedAt: httpjson.ISO(r.UpdatedAt), IsDefault: r.Name == "Default"}
			if t.IsDefault {
				edited[t.Type] = t
			} else {
				normal[t.Type] = append(normal[t.Type], t)
			}
		}
		builtins := defaults()
		out := make([]Template, 0, len(builtins)+len(rows))
		for _, b := range builtins {
			def := b
			if v, ok := edited[b.Type]; ok {
				def = v
			}
			out = append(out, decorate(def))
			for _, t := range normal[b.Type] {
				out = append(out, decorate(t))
			}
		}
		return out, nil
	})
}

type state struct {
	template Template
	doc      Document
	current  int64
	pending  *Revision
}

func active(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (state, error) {
	var current Template
	found := false
	row, e := q.ReadTemplateRow(ctx, id)
	switch {
	case e == nil:
		current = Template{ID: row.ID.String(), Type: row.Type, IsDefault: row.Name == "Default", Name: row.Name, Body: row.Body, UpdatedAt: httpjson.ISO(row.UpdatedAt)}
		found = true
	case errors.Is(e, pgx.ErrNoRows):
		for _, b := range defaults() {
			if b.ID == id.String() {
				current = b
				found = true
				break
			}
		}
	default:
		return state{}, fmt.Errorf("read template: %w", e)
	}
	if !found {
		return state{}, &missingRevision{}
	}
	head, e := q.LatestTemplateRevision(ctx, id)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return state{}, fmt.Errorf("read latest template revision: %w", e)
	}
	d := document(current)
	st := state{template: current, doc: d, current: revNumber(head.Revision, d, revisionDoc(head))}
	if head.Revision == 0 || st.current != int64(head.Revision) {
		kind := "updated"
		if head.Revision == 0 {
			kind = "baseline"
		} else if current.IsBuiltIn {
			kind = "builtin_updated"
		}
		st.pending = &Revision{Number: st.current, CreatedAt: current.UpdatedAt, Kind: kind, IsBuiltIn: current.IsBuiltIn}
	}
	return st, nil
}
func (s *Store) History(ctx context.Context, id uuid.UUID, before *int32) (History, error) {
	return read(ctx, s, func(q *sqlcgen.Queries) (History, error) {
		st, e := active(ctx, q, id)
		if e != nil {
			return History{}, e
		}
		rows, e := q.PageTemplateRevisions(ctx, sqlcgen.PageTemplateRevisionsParams{TemplateID: id, BeforeRevision: before})
		if e != nil {
			return History{}, fmt.Errorf("read template history page: %w", e)
		}
		out := History{CurrentRevision: st.current, Revisions: make([]Revision, 0, len(rows)+1)}
		if st.pending != nil && (before == nil || st.pending.Number < int64(*before)) {
			out.Revisions = append(out.Revisions, *st.pending)
		}
		for _, r := range rows {
			var actor *Actor
			if r.ActorName != nil && *r.ActorName != "" && r.ActorType != nil && *r.ActorType != "" {
				actor = &Actor{*r.ActorType, *r.ActorName}
			}
			out.Revisions = append(out.Revisions, Revision{Number: int64(r.Revision), CreatedAt: httpjson.ISO(r.CreatedAt), Kind: r.Kind, Actor: actor, RestoredFrom: r.RestoredFrom, IsBuiltIn: r.IsBuiltIn})
		}
		const pageSize = 30
		if len(out.Revisions) > pageSize {
			n := out.Revisions[pageSize-1].Number
			out.NextBefore = &n
			out.Revisions = out.Revisions[:pageSize]
		}
		return out, nil
	})
}
func (s *Store) Diff(ctx context.Context, id uuid.UUID, rev int32) (Diff, error) {
	return read(ctx, s, func(q *sqlcgen.Queries) (Diff, error) {
		st, e := active(ctx, q, id)
		if e != nil {
			return Diff{}, e
		}
		out := Diff{CurrentRevision: st.current, TargetRevision: int64(rev), Before: st.doc, After: st.doc}
		if int64(rev) != st.current {
			r, e := q.TemplateRevisionAt(ctx, sqlcgen.TemplateRevisionAtParams{TemplateID: id, Revision: rev})
			if errors.Is(e, pgx.ErrNoRows) {
				return Diff{}, &missingRevision{current: &st.current}
			}
			if e != nil {
				return Diff{}, fmt.Errorf("read template revision: %w", e)
			}
			out.After = revisionDoc(r)
		}
		return out, nil
	})
}
func write[T any](ctx context.Context, s *Store, fn func(*sqlcgen.Queries) (T, error)) (T, error) {
	var out T
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error { v, e := fn(sqlcgen.New(tx)); out = v; return e })
	if err != nil {
		var zero T
		return zero, fmt.Errorf("write template: %w", err)
	}
	return out, nil
}
func nameClash(err error) bool {
	var e *pgconn.PgError
	return errors.As(err, &e) && e.Code == "23505" && e.ConstraintName == "subscription_templates_type_name_key"
}
func absent(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
