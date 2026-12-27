// Package profilehistory reads the operator metadata and saved operator documents of profiles.
package profilehistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilehistory/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ db *pgxpool.Pool }

func New(db *pgxpool.Pool) *Store { return &Store{db} }

var errMissing = errors.New("profile revision not found")

type Actor struct {
	Type string `json:"type"`
	Name string `json:"name"`
}
type Summary struct {
	Revision     int32   `json:"revision"`
	CreatedAt    string  `json:"createdAt"`
	Kind         string  `json:"kind"`
	RestoredFrom *int32  `json:"restoredFrom"`
	Source       *string `json:"source"`
	Actor        *Actor  `json:"actor"`
}
type History struct {
	CurrentRevision int32     `json:"currentRevision"`
	Revisions       []Summary `json:"revisions"`
	NextBefore      *int32    `json:"nextBefore"`
}
type Change struct {
	Path   []string `json:"path"`
	Before any      `json:"before"`
	After  any      `json:"after"`
	Kind   string   `json:"kind"`
}
type Diff struct {
	CurrentRevision        int32    `json:"currentRevision"`
	TargetRevision         int32    `json:"targetRevision"`
	Changes                []Change `json:"changes"`
	ProtectedConfigChanged bool     `json:"protectedConfigChanged"`
}

func withHead[T any](ctx context.Context, s *Store, id uuid.UUID, f func(*sqlcgen.Queries, sqlcgen.ProfileHistoryHeadRow) (T, error)) (T, error) {
	var result T
	e := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		h, err := q.ProfileHistoryHead(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMissing
		}
		if err != nil {
			return fmt.Errorf("read profile revision head: %w", err)
		}
		result, err = f(q, h)
		return err
	})
	if e != nil {
		var zero T
		return zero, fmt.Errorf("read profile history: %w", e)
	}
	return result, nil
}

func (s *Store) History(ctx context.Context, id uuid.UUID, before *int32) (History, error) {
	return withHead(ctx, s, id, func(q *sqlcgen.Queries, h sqlcgen.ProfileHistoryHeadRow) (History, error) {
		out := History{CurrentRevision: h.Head, Revisions: []Summary{}}
		if h.Head == 0 {
			out.CurrentRevision = 1
			if before == nil || *before > 1 {
				out.Revisions = append(out.Revisions, Summary{Revision: 1, CreatedAt: httpjson.ISO(h.UpdatedAt), Kind: "baseline"})
			}
			return out, nil
		}
		rows, e := q.PageProfileRevisions(ctx, sqlcgen.PageProfileRevisionsParams{ProfileID: id, BeforeRevision: before})
		if e != nil {
			return History{}, fmt.Errorf("page profile revisions: %w", e)
		}
		if len(rows) > 30 {
			out.NextBefore = new(rows[29].Revision)
			rows = rows[:30]
		}
		for _, r := range rows {
			v := Summary{Revision: r.Revision, CreatedAt: httpjson.ISO(r.CreatedAt), Kind: r.Kind, Source: r.Source, RestoredFrom: r.RestoredFrom}
			if r.ActorType != nil && *r.ActorType != "" && r.ActorName != nil && *r.ActorName != "" {
				v.Actor = &Actor{*r.ActorType, *r.ActorName}
			}
			out.Revisions = append(out.Revisions, v)
		}
		return out, nil
	})
}
func (s *Store) Compare(ctx context.Context, id uuid.UUID, target int32) (Diff, error) {
	return withHead(ctx, s, id, func(q *sqlcgen.Queries, h sqlcgen.ProfileHistoryHeadRow) (Diff, error) {
		out := Diff{CurrentRevision: max(1, h.Head), TargetRevision: target, Changes: []Change{}}
		if out.CurrentRevision == target {
			return out, nil
		}
		if h.Head == 0 {
			return Diff{}, errMissing
		}
		// Both documents are the saved operator projection. The live profile config
		// (keys, credentials and other managed fields) is never queried by these routes.
		read := func(n int32) (any, int32, error) {
			r, e := q.ProfileRevisionDocument(ctx, sqlcgen.ProfileRevisionDocumentParams{ProfileID: id, Revision: n})
			if errors.Is(e, pgx.ErrNoRows) {
				return nil, 0, errMissing
			}
			if e != nil {
				return nil, 0, fmt.Errorf("load profile revision: %w", e)
			}
			var v any
			if e = json.Unmarshal(r.Document, &v); e != nil {
				return nil, 0, errors.New("invalid stored profile revision")
			}
			return v, r.ProtectedVersion, nil
		}
		head, hp, e := read(h.Head)
		if e != nil {
			return Diff{}, e
		}
		prev, pp, e := read(target)
		if e != nil {
			return Diff{}, e
		}
		out.ProtectedConfigChanged = hp != pp
		changes(head, true, prev, true, []string{}, &out.Changes)
		return out, nil
	})
}
func changes(a any, hasA bool, b any, hasB bool, path []string, out *[]Change) {
	if hasA && hasB {
		if reflect.DeepEqual(a, b) {
			return
		}
		ao, okA := a.(map[string]any)
		bo, okB := b.(map[string]any)
		if okA && okB {
			keys := make([]string, 0, len(ao)+len(bo))
			for k := range ao {
				keys = append(keys, k)
			}
			for k := range bo {
				if _, ok := ao[k]; !ok {
					keys = append(keys, k)
				}
			}
			slices.SortFunc(keys, func(x, y string) int { return slices.Compare(utf16.Encode([]rune(x)), utf16.Encode([]rune(y))) })
			for _, k := range keys {
				av, ea := ao[k]
				bv, eb := bo[k]
				changes(av, ea, bv, eb, append(path, k), out)
			}
			return
		}
	}
	kind := "changed"
	if !hasA {
		kind = "added"
	} else if !hasB {
		kind = "removed"
	}
	*out = append(*out, Change{Path: slices.Clone(path), Before: a, After: b, Kind: kind})
}

type EditDependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckProfileCore(context.Context, pgx.Tx, uuid.UUID, string, *string, *int, bool) error
	EnqueueProfileUpdated(context.Context, pgx.Tx, uuid.UUID) error
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

func readEditState(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (editState, error) {
	var s editState
	r, e := q.LockProfileForEdit(ctx, id)
	if errors.Is(e, pgx.ErrNoRows) {
		return s, message(404, "NOT_FOUND", "Profile "+id.String()+" not found")
	}
	if e != nil {
		return s, errors.New("lock profile failed")
	}
	s.row = r
	var value any
	if e = json.Unmarshal(r.Config, &value); e != nil {
		return s, errors.New("invalid stored profile configuration")
	}
	s.cfg, _ = value.(map[string]any)
	if s.cfg == nil {
		s.nonObject = true
		s.cfg = map[string]any{}
	}
	h, e := q.ProfileHistoryHead(ctx, id)
	if e != nil {
		return s, errors.New("read profile head failed")
	}
	s.current = max(1, h.Head)
	s.protected = 1
	s.legacy = h.Head == 0
	if s.legacy {
		s.doc = docOf(r, s.cfg)
	} else {
		d, e := q.ProfileRevisionDocument(ctx, sqlcgen.ProfileRevisionDocumentParams{ProfileID: id, Revision: h.Head})
		if e != nil {
			return s, errors.New("load current profile document failed")
		}
		if json.Unmarshal(d.Document, &s.doc) != nil {
			return s, errors.New("invalid current profile document")
		}
		s.protected = d.ProtectedVersion
	}
	return s, nil
}
func restoreInput(ctx context.Context, q *sqlcgen.Queries, s editState, target int32) (profileinput.Edit, map[string]any, error) {
	d := s.doc
	pv := s.protected
	if target != s.current {
		r, e := q.ProfileRevisionDocument(ctx, sqlcgen.ProfileRevisionDocumentParams{ProfileID: s.row.ID, Revision: target})
		if errors.Is(e, pgx.ErrNoRows) {
			return nil, nil, errMissing
		}
		if e != nil {
			return nil, nil, errors.New("read restore target failed")
		}
		d = nil
		if json.Unmarshal(r.Document, &d) != nil {
			return nil, nil, reject(409, "PROFILE_REVISION_INCOMPATIBLE", &s.current)
		}
		pv = r.ProtectedVersion
	}
	prot := s.row.Protocol
	if s.nonObject || !profileinput.KnownProtocol(prot) {
		return nil, nil, reject(409, "PROFILE_REVISION_INCOMPATIBLE", &s.current)
	}
	if prot == "mtproto" && pv != s.protected {
		return nil, nil, reject(409, "PROFILE_REVISION_PROTECTED", &s.current)
	}
	cfg, ok := d["config"].(map[string]any)
	if !ok || !reflect.DeepEqual(profilecreate.OperatorConfig(prot, cfg), cfg) {
		return nil, nil, reject(409, "PROFILE_REVISION_INCOMPATIBLE", &s.current)
	}
	merged := maps.Clone(cfg)
	maps.Copy(merged, protectedConfig(prot, s.cfg))
	v := map[string]any{"name": d["name"], "description": d["description"], "enabled": d["enabled"]}
	if d["engine"] != val(s.row.Engine) {
		v["engine"] = d["engine"]
	}
	if !reflect.DeepEqual(d["awgProtocol"], docOf(s.row, s.cfg)["awgProtocol"]) {
		v["awgProtocol"] = d["awgProtocol"]
	}
	if !reflect.DeepEqual(merged, s.cfg) {
		v["config"] = merged
	}
	ed, e := profileinput.ParseEdit(v)
	if e != nil {
		return nil, nil, reject(409, "PROFILE_REVISION_INCOMPATIBLE", nil)
	}
	return ed, d, nil
}
func (s *Store) Restore(ctx context.Context, deps EditDependencies, id uuid.UUID, rev, expected int32, actor *Actor) (RestoreResult, error) {
	if deps == nil {
		return RestoreResult{}, errors.New("profile edit effects unavailable")
	}
	var result RestoreResult
	err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		st, e := readEditState(ctx, q, id)
		if e != nil {
			return e
		}
		if st.current != expected {
			return reject(409, "PROFILE_REVISION_CONFLICT", &st.current)
		}
		ed, target, e := restoreInput(ctx, q, st, rev)
		if e != nil {
			return e
		}
		_, n, e := applyEdit(ctx, tx, deps, st, ed, target, &rev, actor, nil)
		if e != nil {
			return e
		}
		result = RestoreResult{n, rev}
		return nil
	})
	if err != nil {
		return RestoreResult{}, fmt.Errorf("restore profile: %w", err)
	}
	return result, nil
}
func applyEdit(ctx context.Context, tx pgx.Tx, deps EditDependencies, st editState, ed profileinput.Edit, target map[string]any, from *int32, actor *Actor, source *string) (sqlcgen.LockProfileForEditRow, int32, error) {
	q := sqlcgen.New(tx)
	old := st.row
	next := old
	cfg := st.cfg
	fail := func(e error) (sqlcgen.LockProfileForEditRow, int32, error) { return old, 0, e }
	if x, ok := ed["name"]; ok {
		next.Name = x.(string)
		if next.Name != old.Name {
			yes, e := q.ExistingProfileName(ctx, sqlcgen.ExistingProfileNameParams{ID: old.ID, Name: next.Name})
			if e != nil {
				return fail(errors.New("read profile name failed"))
			}
			if yes {
				return fail(message(409, "CONFLICT", fmt.Sprintf("Profile name \"%s\" already in use", next.Name)))
			}
		}
	}
	if v, ok := ed["description"]; ok {
		next.Description = strFrom(v)
	}
	if v, ok := ed["enabled"]; ok {
		next.Enabled = v.(bool)
	}
	if v, ok := ed["engine"]; ok {
		next.Engine = strFrom(v)
		if !profileinput.ValidEngine(old.Protocol, next.Engine) {
			return fail(errors.New("invalid profile engine"))
		}
	}
	if v, ok := ed["awgProtocol"]; ok {
		if old.Protocol != "amneziawg" {
			return fail(&EditRefusal{400, map[string]any{"error": "INVALID", "message": "awgProtocol is for amneziawg profiles only", "path": []string{"awgProtocol"}}})
		}
		next.AwgProtocol = int16From(v)
	}
	raw, changingConfig := ed["config"]
	if changingConfig {
		c, e := profileinput.ConfigForEdit(old.Protocol, raw)
		if e != nil {
			if from != nil {
				if candidate, ok := raw.(map[string]any); ok {
					if issue := profileinput.XHTTPIssue(old.Protocol, candidate, nil); issue != nil {
						return fail(&EditRefusal{409, map[string]any{"error": "PROFILE_REVISION_INCOMPATIBLE", "message": issue["message"], "path": issue["path"]}})
					}
				}
				return fail(reject(409, "PROFILE_REVISION_INCOMPATIBLE", nil))
			}
			return fail(e)
		}
		if from == nil && old.Protocol == "xray" { // Missing socket options keep their previous values; explicit null removes them.
			for _, k := range []string{"tcpUserTimeout", "tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
				if _, ok := c[k]; !ok {
					if v, exists := st.cfg[k]; exists {
						c[k] = v
					}
				}
			}
		}
		cfg, e = profilecreate.PrepareEditedConfig(old.Protocol, c, st.cfg, from != nil)
		if errors.Is(e, profilecreate.ErrProtectedKey) {
			return fail(reject(409, "PROFILE_REVISION_PROTECTED", nil))
		}
		if e != nil {
			return fail(e)
		}
	}
	// An omitted option may have been inherited from a different transport.
	// Never block disabling a legacy profile solely because of its old values.
	if next.Enabled || changingConfig {
		if e := hostcreate.CheckXHTTP(old.Protocol, cfg, nil); e != nil {
			return fail(e)
		}
	}
	bindings, e := q.BoundProfileSockets(ctx, old.ID)
	if e != nil {
		return fail(errors.New("read profile bindings failed"))
	}
	live := map[uuid.UUID]string{}
	var liveIDs []uuid.UUID
	for _, b := range bindings {
		if _, ok := live[b.NodeID]; ok {
			continue
		}
		name, found, e := deps.NodeName(ctx, tx, b.NodeID)
		if e != nil {
			return fail(e)
		}
		if found {
			live[b.NodeID] = name
			liveIDs = append(liveIDs, b.NodeID)
		}
	}
	engineMove := catalog.EffectiveEngine(old.Protocol, old.Engine) != catalog.EffectiveEngine(old.Protocol, next.Engine)
	generationMove := !reflect.DeepEqual(old.AwgProtocol, next.AwgProtocol) && next.AwgProtocol != nil && *next.AwgProtocol == 3
	if engineMove || generationMove {
		var gen *int
		if next.AwgProtocol != nil {
			gen = new(int(*next.AwgProtocol))
		}
		for _, id := range liveIDs {
			if e = deps.CheckProfileCore(ctx, tx, id, old.Protocol, next.Engine, gen, engineMove); e != nil {
				return fail(e)
			}
		}
	}
	if e = checkFamily(old.Protocol, next.Engine, cfg, "config"); e != nil {
		return fail(e)
	}
	type move struct {
		b  sqlcgen.BoundProfileSocketsRow
		tr string
	}
	var moves []move
	var conflicts []map[string]any
	var words []string
	var blocked string
	for _, b := range bindings {
		var over map[string]any
		if len(b.Overrides) > 0 && json.Unmarshal(b.Overrides, &over) != nil {
			return fail(errors.New("invalid stored binding overrides"))
		}
		before := hostcreate.EditedAdapter{ID: old.ID, Protocol: old.Protocol, Engine: old.Engine, AWG: old.AwgProtocol, Config: st.cfg}
		after := hostcreate.EditedAdapter{ID: old.ID, Protocol: old.Protocol, Engine: next.Engine, AWG: next.AwgProtocol, Config: cfg}
		if n, ok := live[b.NodeID]; ok && (changingConfig || engineMove || !reflect.DeepEqual(old.AwgProtocol, next.AwgProtocol)) {
			if e = hostcreate.CheckEditedSlot(ctx, tx, b.NodeID, n, b.ID, over, before, after); e != nil {
				return fail(e)
			}
		}
		if next.Enabled || changingConfig {
			if e = hostcreate.CheckXHTTP(old.Protocol, cfg, over); e != nil {
				return fail(e)
			}
		}
		effective := maps.Clone(cfg)
		maps.Copy(effective, over)
		if e = checkFamily(old.Protocol, next.Engine, effective, "overrides"); e != nil {
			return fail(e)
		}
		tr := hostcreate.EditedTransport(old.Protocol, effective["network"])
		if !changingConfig || b.Transport == tr {
			continue
		}
		other, e := q.OtherSocketProfile(ctx, sqlcgen.OtherSocketProfileParams{NodeID: b.NodeID, Port: b.Port, Transport: tr, ProfileID: old.ID})
		if e == nil {
			n := live[b.NodeID]
			if blocked == "" {
				blocked = tr
			}
			words = append(words, fmt.Sprintf("node \"%s\" port %d/%s (held by profile \"%s\")", n, b.Port, strings.ToUpper(blocked), other))
			conflicts = append(conflicts, map[string]any{"nodeName": n, "port": b.Port, "conflictProfile": other})
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return fail(errors.New("read conflicting profile socket failed"))
		}
		moves = append(moves, move{b, tr})
	}
	if len(conflicts) > 0 {
		msg := "Moving this profile to " + strings.ToUpper(blocked) + " would collide on: " + strings.Join(words, "; ") + ". Change the port on those nodes first, or leave the transport as it is."
		return fail(&EditRefusal{409, map[string]any{"error": "TRANSPORT_MOVE_BLOCKED", "message": msg, "transport": blocked, "conflicts": conflicts}})
	}
	doc := docOf(next, cfg)
	protChanged := (st.nonObject && changingConfig) || !reflect.DeepEqual(protectedConfig(old.Protocol, st.cfg), protectedConfig(old.Protocol, cfg))
	if from != nil {
		if protChanged {
			return fail(reject(409, "PROFILE_REVISION_PROTECTED", &st.current))
		}
		if !reflect.DeepEqual(doc, target) {
			return fail(reject(409, "PROFILE_REVISION_INCOMPATIBLE", &st.current))
		}
	}
	for _, m := range moves {
		if e = q.EditProfileTransport(ctx, sqlcgen.EditProfileTransportParams{ID: m.b.ID, Transport: m.tr}); e != nil {
			return fail(errors.New("update binding transport failed"))
		}
	}
	if changingConfig {
		next.Config, e = rawOf(cfg)
		if e != nil {
			return fail(e)
		}
	}
	if len(ed) > 0 {
		link := old.Enabled != next.Enabled || !reflect.DeepEqual(old.Engine, next.Engine) || !reflect.DeepEqual(old.AwgProtocol, next.AwgProtocol) || !reflect.DeepEqual(cfg, st.cfg)
		stamp, e := q.ApplyProfileEdit(ctx, sqlcgen.ApplyProfileEditParams{ID: old.ID, Name: next.Name, Enabled: next.Enabled, Engine: next.Engine, AwgProtocol: next.AwgProtocol, Description: next.Description, Config: next.Config, LinkChanged: link})
		if e != nil {
			var pe *pgconn.PgError
			if errors.As(e, &pe) && pe.Code == "23505" && pe.ConstraintName == "profiles_name_key" {
				if from != nil {
					return fail(reject(409, "PROFILE_REVISION_INCOMPATIBLE", nil))
				}
				return fail(message(409, "CONFLICT", fmt.Sprintf("Profile name \"%s\" already in use", next.Name)))
			}
			return fail(errors.New("update profile failed"))
		}
		next.UpdatedAt = stamp
	}
	if st.legacy {
		raw, e := rawOf(st.doc)
		if e != nil {
			return fail(e)
		}
		if e = q.SaveProfileEditRevision(ctx, sqlcgen.SaveProfileEditRevisionParams{ProfileID: old.ID, Revision: 1, Stamp: old.UpdatedAt, Kind: "baseline", Document: raw, ProtectedVersion: 1}); e != nil {
			return fail(errors.New("write baseline failed"))
		}
	}
	n := st.current
	if from != nil || protChanged || !reflect.DeepEqual(doc, st.doc) {
		if n == math.MaxInt32 {
			return fail(errors.New("profile revision exhausted"))
		}
		n++
		pv := st.protected
		if protChanged {
			if pv == math.MaxInt32 {
				return fail(errors.New("profile protected version exhausted"))
			}
			pv++
		}
		kind := "updated"
		if from != nil {
			kind = "restored"
		}
		raw, e := rawOf(doc)
		if e != nil {
			return fail(e)
		}
		v := sqlcgen.SaveProfileEditRevisionParams{ProfileID: old.ID, Revision: n, Stamp: next.UpdatedAt, Kind: kind, Document: raw, Source: source, RestoredFrom: from, ProtectedVersion: pv}
		if actor != nil {
			v.ActorType = &actor.Type
			v.ActorName = &actor.Name
		}
		if e = q.SaveProfileEditRevision(ctx, v); e != nil {
			return fail(errors.New("write profile revision failed"))
		}
	}
	if e = deps.EnqueueProfileUpdated(ctx, tx, old.ID); e != nil {
		return fail(errors.New("enqueue profile notification failed"))
	}
	seen := map[uuid.UUID]bool{}
	for _, b := range bindings {
		if _, ok := live[b.NodeID]; ok && !seen[b.NodeID] {
			if e = deps.EnqueueInboundSync(ctx, tx, b.NodeID); e != nil {
				return fail(errors.New("enqueue bound node update failed"))
			}
			seen[b.NodeID] = true
		}
	}
	return next, n, nil
}

type UpdateDependencies interface {
	EditDependencies
	ProfileUserCount(context.Context, pgx.Tx, uuid.UUID) (int, error)
}

func (s *Store) Update(ctx context.Context, deps UpdateDependencies, id uuid.UUID, ed profileinput.Edit, actor *Actor, source *string, restricted bool) (profilecreate.Profile, error) {
	var out profilecreate.Profile
	if deps == nil {
		return out, errors.New("profile update dependencies unavailable")
	}
	e := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		st, err := readEditState(ctx, q, id)
		if err != nil {
			return err
		}
		if v, ok := ed["config"]; ok && restricted {
			ed = maps.Clone(ed)
			ed["config"] = keepOmittedKeys(v, st.cfg)
		}
		r, _, err := applyEdit(ctx, tx, deps, st, ed, nil, nil, actor, source)
		if err != nil {
			return err
		}
		n, err := q.CountProfileBindings(ctx, id)
		if err != nil {
			return errors.New("count profile bindings failed")
		}
		u, err := deps.ProfileUserCount(ctx, tx, id)
		if err != nil {
			return errors.New("count profile users failed")
		}
		out = profilecreate.Profile{ID: r.ID, Name: r.Name, Protocol: r.Protocol, Engine: r.Engine, EffectiveEngine: catalog.EffectiveEngine(r.Protocol, r.Engine), Description: r.Description, Config: r.Config, Enabled: r.Enabled, AwgProtocol: r.AwgProtocol, BindingCount: int(n), UserCount: u, CreatedAt: httpjson.ISO(r.CreatedAt), UpdatedAt: httpjson.ISO(r.UpdatedAt)}
		return nil
	})
	if e != nil {
		return profilecreate.Profile{}, fmt.Errorf("update profile: %w", e)
	}
	return out, nil
}
