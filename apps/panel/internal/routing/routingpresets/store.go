package routingpresets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/edits"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routingpresets/sqlcgen"
)

// DBStore reads the old backend's table.
type DBStore struct{ queries *sqlcgen.Queries }

// NewDBStore wraps the pool.
func NewDBStore(pool *pgxpool.Pool) *DBStore { return &DBStore{queries: sqlcgen.New(pool)} }

// List reads the operator's presets by name.
func (s *DBStore) List(ctx context.Context) ([]Row, error) {
	rows, err := s.queries.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, Row{ID: r.ID.String(), Name: r.Name, Rules: r.Rules})
	}
	return out, nil
}

// Writer edits custom device presets and atomically removes stale assignments.
type Writer struct {
	pool *pgxpool.Pool
	refs edits.PresetReferences
}

func NewWriter(pool *pgxpool.Pool, refs edits.PresetReferences) *Writer {
	return &Writer{pool: pool, refs: refs}
}
func nameTaken(n string) error {
	msg := fmt.Sprintf("A routing preset named \"%s\" already exists", n)
	if builtin(n) {
		msg = fmt.Sprintf("\"%s\" is the name of a built-in preset", n)
	}
	return &kernel.Refusal{Code: "NAME_TAKEN", Message: msg, Fields: map[string]any{"field": "name"}}
}
func missing(raw string) error {
	return &kernel.Refusal{Code: "NOT_FOUND", Message: "Routing preset " + raw + " not found"}
}
func checkRules(ctx context.Context, q *sqlcgen.Queries, rules []storedRule) error {
	var all, slugs []string
	seen := map[string]bool{}
	for _, r := range rules {
		for _, m := range r.Match {
			if !seen[m] {
				all = append(all, m)
				seen[m] = true
				if g := deviceList.FindStringSubmatch(m); g != nil {
					slugs = append(slugs, g[2])
				}
			}
		}
	}
	editable := map[string]bool{}
	if len(slugs) > 0 {
		rows, err := q.EditableDeviceLists(ctx, slugs)
		if err != nil {
			return fmt.Errorf("read editable device lists: %w", err)
		}
		for _, r := range rows {
			prefix := "ext:"
			if r.Kind == "geoip" {
				prefix = "ext-ip:"
			}
			editable[prefix+r.Name+":list"] = true
		}
	}
	var unknown []string
	for _, m := range all {
		if !permitted(m) && !editable[m] {
			unknown = append(unknown, m)
		}
	}
	if len(unknown) > 0 {
		return &kernel.Refusal{Code: "ROUTING_PRESET_ENTRY_UNKNOWN", Message: "not a matcher a device rule can carry: " + edits.Quoted(unknown) + ". Names: geosite:TAG, domain:NAME, full:NAME, keyword:WORD, regexp:PATTERN, a hostname. Addresses: geoip:TAG, an IP or a CIDR. Ports: port:N or port:N-M. An external file is only available on nodes. Use the reference from an editable rule list for a device.", Fields: map[string]any{"entries": unknown}}
	}
	refs := map[string][]*entries.GeoRef{}
	var sets []string
	for _, kind := range []string{"geosite", "geoip"} {
		for _, m := range all {
			if strings.HasPrefix(m, kind+":") {
				if r := entries.ParseGeoRef(m, kind); r != nil {
					refs[kind] = append(refs[kind], r)
				}
			}
		}
		if len(refs[kind]) > 0 {
			sets = append(sets, kind)
		}
	}
	if len(sets) == 0 {
		return nil
	}
	rows, err := q.VerifiedTags(ctx, sets)
	if err != nil {
		return fmt.Errorf("read verified geo tags: %w", err)
	}
	have := map[string]map[string]bool{}
	for _, r := range rows {
		var tags []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(r.Tags, &tags); err != nil {
			return fmt.Errorf("decode verified geo tags: %w", err)
		}
		have[r.Name] = map[string]bool{}
		for _, tag := range tags {
			have[r.Name][names.Lower(tag.Name)] = true
		}
	}
	var absent []string
	for _, kind := range sets {
		if tags := have[kind]; tags != nil {
			for _, r := range refs[kind] {
				if !tags[r.BaseTag] {
					absent = append(absent, r.Entry)
				}
			}
		}
	}
	if len(absent) > 0 {
		return &kernel.Refusal{Code: "ROUTING_PRESET_GEO_TAG_UNKNOWN", Message: "the panel's built-in geo sets have no such tag: " + edits.Quoted(absent) + ". Pick a tag from the set (Geo sets screen); a misspelled tag matches nothing on the device.", Fields: map[string]any{"entries": absent}}
	}
	return nil
}
func (w *Writer) save(ctx context.Context, id *uuid.UUID, raw string, in edit) (Preset, error) {
	var row sqlcgen.RoutingPreset
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		var err error
		if id != nil {
			row, err = q.LockPreset(ctx, *id)
			if errors.Is(err, pgx.ErrNoRows) {
				return missing(raw)
			}
			if err != nil {
				return fmt.Errorf("lock preset: %w", err)
			}
		}
		if in.name != nil {
			if builtin(*in.name) {
				return nameTaken(*in.name)
			}
			used, err := q.HasName(ctx, sqlcgen.HasNameParams{Name: *in.name, ExceptID: id})
			if err != nil {
				return fmt.Errorf("find preset name: %w", err)
			}
			if used {
				return nameTaken(*in.name)
			}
		}
		var rules []byte
		if in.rules != nil {
			if err = checkRules(ctx, q, in.rules); err != nil {
				return err
			}
			rules, err = json.Marshal(in.rules)
			if err != nil {
				return fmt.Errorf("encode preset rules: %w", err)
			}
		}
		if id == nil {
			row, err = q.AddPreset(ctx, sqlcgen.AddPresetParams{Name: *in.name, Rules: rules})
		} else if in.rules != nil || in.name != nil {
			row, err = q.ChangePreset(ctx, sqlcgen.ChangePresetParams{ID: *id, Name: in.name, Rules: rules})
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && in.name != nil {
			return nameTaken(*in.name)
		}
		if err != nil {
			return fmt.Errorf("write preset: %w", err)
		}
		return nil
	})
	if err != nil {
		return Preset{}, fmt.Errorf("save routing preset: %w", err)
	}
	sid := row.ID.String()
	return Preset{ID: sid, Name: row.Name, Rules: withIDs(sid, parseRules(row.Rules))}, nil
}
func (w *Writer) remove(ctx context.Context, id uuid.UUID, raw string) error {
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		_, err := q.LockPreset(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return missing(raw)
		}
		if err != nil {
			return fmt.Errorf("lock preset: %w", err)
		}
		use, err := w.refs.PresetUse(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("read preset use: %w", err)
		}
		var parts []string
		if use.UserCount > 0 {
			parts = append(parts, fmt.Sprintf("%d user(s)", use.UserCount))
		}
		if use.SquadCount > 0 {
			parts = append(parts, fmt.Sprintf("%d squad(s)", use.SquadCount))
		}
		if len(parts) > 0 {
			return &kernel.Refusal{Code: "ROUTING_PRESET_IN_USE", Message: "the preset is assigned to " + strings.Join(parts, " and ") + ": move them to another preset first", Fields: map[string]any{"users": use.Users, "squads": use.Squads, "userCount": use.UserCount, "squadCount": use.SquadCount}}
		}
		if err := w.refs.ClearDeletedPresetUsers(ctx, tx, id); err != nil {
			return fmt.Errorf("clear obsolete assignments: %w", err)
		}
		if err := q.DropPreset(ctx, id); err != nil {
			return fmt.Errorf("remove preset: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("delete routing preset: %w", err)
	}
	return nil
}
