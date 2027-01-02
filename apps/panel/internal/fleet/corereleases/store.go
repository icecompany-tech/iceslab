package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	db    *pgxpool.Pool
	fetch fetchMeta
}

// Installation lookups must use the same transaction that creates the ticket.
type installTx = pgx.Tx

var errRecipeNodeMissing = errors.New("recipe node missing")

func readNodeCoreRecipes(ctx context.Context, db *pgxpool.Pool, id uuid.UUID) ([]byte, error) {
	raw, err := sqlcgen.New(db).ReadNodeCoreRecipes(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRecipeNodeMissing
	}
	if err != nil {
		return nil, fmt.Errorf("read core recipes: %w", err)
	}
	return raw, nil
}

func lockNodeCoreRecipes(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) ([]byte, error) {
	raw, err := q.LockNodeCoreRecipes(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRecipeNodeMissing
	}
	if err != nil {
		return nil, fmt.Errorf("lock core recipes: %w", err)
	}
	return raw, nil
}

func withRecipeWriteTx(ctx context.Context, db *pgxpool.Pool, fn func(*sqlcgen.Queries) error) error {
	if err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return fn(sqlcgen.New(tx))
	}); err != nil {
		return fmt.Errorf("write recipe selection: %w", err)
	}
	return nil
}

func New(db *pgxpool.Pool) *Store { return &Store{db: db, fetch: metadataHTTP()} }
func (s *Store) Inventory(ctx context.Context, lang string) ([]inventoryRow, error) {
	b, e := sqlcgen.New(s.db).InventoryInputs(ctx)
	if e != nil {
		return nil, errors.New("read operator catalog failed")
	}
	var in inventoryInput
	if json.Unmarshal(b, &in) != nil {
		return nil, storedProblem("core inventory")
	}
	return buildInventory(in, lang)
}

func stamp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return httpjson.ISO(*t)
}
func (s *Store) Hysteria(ctx context.Context, choices bool) (obj, error) {
	q := sqlcgen.New(s.db)
	if !choices {
		if e := q.InitHysteria(ctx); e != nil {
			return nil, errors.New("initialize Hysteria settings failed")
		}
	}
	var out obj
	e := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := q.WithTx(tx)
		src, e := q.HysteriaSources(ctx)
		if e != nil && (!choices || !errors.Is(e, pgx.ErrNoRows)) {
			return errors.New("read Hysteria settings failed")
		}
		rows, e := q.HysteriaReleases(ctx)
		if e != nil {
			return errors.New("read Hysteria releases failed")
		}
		if choices {
			out, e = hyChoices(src, rows)
		} else {
			out, e = hyCatalog(src, rows)
		}
		return e
	})
	if e != nil {
		return nil, fmt.Errorf("read Hysteria: %w", e)
	}
	return out, nil
}
func lookup(ctx context.Context, q *sqlcgen.Queries, id string) (entry, error) {
	if v, ok := primary[id]; ok {
		return v, nil
	}
	uid, e := uuid.Parse(id)
	if e != nil {
		return entry{}, deny(404, "CATALOG_NOT_FOUND")
	}
	r, e := q.ManagedEntry(ctx, uid)
	if errors.Is(e, pgx.ErrNoRows) || e == nil && !managed(r.Adapter) {
		return entry{}, deny(404, "CATALOG_NOT_FOUND")
	}
	if e != nil {
		return entry{}, errors.New("read catalog entry failed")
	}
	return entry{ID: r.ID.String(), Name: r.Name, Adapter: r.Adapter, Source: r.Source, Repository: r.Repository}, nil
}
func stateOf(ctx context.Context, q *sqlcgen.Queries, e entry) (mState, error) {
	p, err := q.ManagedPolicy(ctx, e.ID)
	present := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		p = defaults(e)
	} else if err != nil {
		return mState{}, errors.New("read catalog policy failed")
	}
	r, err := q.ManagedReleases(ctx, e.ID)
	if err != nil {
		return mState{}, errors.New("read catalog versions failed")
	}
	state, err := managedState(e, p, r)
	state.PolicyPresent = present
	return state, err
}
func (s *Store) Managed(ctx context.Context, id, arch string, choose, wizard bool) (obj, error) {
	var out obj
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		entry, e := lookup(ctx, q, id)
		if e != nil {
			return e
		}
		state, e := stateOf(ctx, q, entry)
		if e != nil {
			return e
		}
		if !choose {
			out, e = state.dto()
			return e
		}
		choices := state.picks(arch)
		rec := state.Policy.Recommended
		if !wizard || !managed(id) {
			out = selection(choices, rec, false)
			return nil
		}
		if rec == nil && !state.PolicyPresent {
			rec = new(static.Manifest[kind(id)].Pinned)
		}
		entries, e := q.WizardEntries(ctx, id)
		if e != nil {
			return errors.New("read wizard catalog entries failed")
		}
		sources := []obj{{"id": entry.ID, "name": entry.Name}}
		for _, row := range entries {
			v, e := lookup(ctx, q, row.ID.String())
			if e != nil {
				return e
			}
			st, e := stateOf(ctx, q, v)
			if e != nil {
				return e
			}
			sources = append(sources, obj{"id": v.ID, "name": v.Name})
			choices = append(choices, st.picks(arch)...)
		}
		out = selection(choices, rec, true)
		out["sources"] = sources
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read managed core: %w", err)
	}
	return out, nil
}

func missing(e error) bool    { return errors.Is(e, pgx.ErrNoRows) }
func labelClash(e error) bool { var p *pgconn.PgError; return errors.As(e, &p) && p.Code == "23505" }
func (s *Store) write(ctx context.Context, fn func(*sqlcgen.Queries) error) error {
	e := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error { return fn(sqlcgen.New(tx)) })
	if e != nil {
		var f *failure
		if errors.As(e, &f) {
			return f
		}
		return errors.New("write release catalog failed")
	}
	return nil
}
