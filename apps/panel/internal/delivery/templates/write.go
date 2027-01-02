package templates

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/templates/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"math"
	"time"
)

type TemplateDTO struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Body      string `json:"body"`
	IsDefault bool   `json:"isDefault"`
	UpdatedAt string `json:"updatedAt"`
}
type editable struct {
	TemplateDTO
	CurrentRevision int64 `json:"currentRevision"`
}

func public(t Template) TemplateDTO {
	return TemplateDTO{t.ID, t.Type, t.Name, t.Body, t.IsDefault, t.UpdatedAt}
}

type edit struct {
	name, body *string
	expected   *int32
}
type writeError struct {
	code, message string
	current       *int64
}

func (e *writeError) Error() string { return e.code }
func nameTaken(t, name string) error {
	m := fmt.Sprintf("a %s template named \"%s\" already exists", t, name)
	if reserved(name) {
		m = "\"Default\" is the built-in template of every type: edit it, or pick another name"
	}
	return &writeError{code: "TEMPLATE_NAME_TAKEN", message: m}
}
func protected(why string) error {
	return &writeError{code: "TEMPLATE_DEFAULT_PROTECTED", message: "the Default template " + why + ": restore it to the built-in body instead"}
}
func standard(id uuid.UUID) (Template, bool) {
	for _, d := range defaults() {
		if d.ID == id.String() {
			return d, true
		}
	}
	return Template{}, false
}
func locked(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (state, error) {
	if e := q.LockTemplate(ctx, id.String()); e != nil {
		return state{}, fmt.Errorf("lock template: %w", e)
	}
	st, e := active(ctx, q, id)
	var m *missingRevision
	if errors.As(e, &m) {
		return state{}, &writeError{code: "NOT_FOUND", message: "Template " + id.String() + " not found"}
	}
	return st, e
}
func expected(st state, n *int32) error {
	if n != nil && int64(*n) != st.current {
		return &writeError{code: "TEMPLATE_REVISION_CONFLICT", current: &st.current}
	}
	return nil
}
func appendRevision(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, st state, doc Document, kind string, actor *Actor, restored *int32) (int64, error) {
	if st.current >= math.MaxInt32 {
		return 0, errors.New("template revision number exhausted")
	}
	if p := st.pending; p != nil {
		instant, e := time.Parse(time.RFC3339Nano, p.CreatedAt)
		if e != nil {
			return 0, errors.New("invalid stored template timestamp")
		}
		e = q.AddTemplateRevision(ctx, sqlcgen.AddTemplateRevisionParams{TemplateID: id, Revision: int32(p.Number), Stamp: &instant, Kind: p.Kind, Name: st.doc.Name, Body: st.doc.Body, IsBuiltIn: st.doc.IsBuiltIn})
		if e != nil {
			return 0, fmt.Errorf("save template baseline: %w", e)
		}
	}
	n := st.current + 1
	r := sqlcgen.AddTemplateRevisionParams{TemplateID: id, Revision: int32(n), Kind: kind, Name: doc.Name, Body: doc.Body, IsBuiltIn: doc.IsBuiltIn, RestoredFrom: restored}
	if actor != nil {
		r.ActorType = &actor.Type
		r.ActorName = &actor.Name
	}
	if e := q.AddTemplateRevision(ctx, r); e != nil {
		return 0, fmt.Errorf("append template revision: %w", e)
	}
	return n, nil
}
func save(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, st state, d Document, kind string, actor *Actor, restored *int32) (editable, error) {
	t := st.template
	if d.IsBuiltIn {
		built, ok := standard(id)
		if !ok {
			return editable{}, errors.New("no built-in template for this ID")
		}
		if e := q.DropActiveTemplate(ctx, id); e != nil {
			return editable{}, fmt.Errorf("remove template override: %w", e)
		}
		t = built
	} else {
		var stamp time.Time
		var e error
		if t.IsBuiltIn {
			stamp, e = q.InsertTemplate(ctx, sqlcgen.InsertTemplateParams{ID: id, Type: t.Type, Name: d.Name, Body: d.Body})
		} else {
			stamp, e = q.ChangeTemplate(ctx, sqlcgen.ChangeTemplateParams{ID: id, Name: d.Name, Body: d.Body})
		}
		if nameClash(e) {
			return editable{}, nameTaken(t.Type, d.Name)
		}
		if e != nil {
			return editable{}, fmt.Errorf("save active template: %w", e)
		}
		t.Name, t.Body, t.IsDefault, t.IsBuiltIn, t.UpdatedAt = d.Name, d.Body, d.Name == "Default", false, httpjson.ISO(stamp)
	}
	n, e := appendRevision(ctx, q, id, st, d, kind, actor, restored)
	if e != nil {
		return editable{}, e
	}
	return editable{public(t), n}, nil
}
func (s *Store) create(ctx context.Context, t, name, body string, actor *Actor) (editable, error) {
	if reserved(name) {
		return editable{}, nameTaken(t, name)
	}
	if e := validateBody(t, body); e != nil {
		return editable{}, e
	}
	return write(ctx, s, func(q *sqlcgen.Queries) (editable, error) {
		id, e := uuid.NewRandom()
		if e != nil {
			return editable{}, errors.New("generate template ID")
		}
		at, e := q.InsertTemplate(ctx, sqlcgen.InsertTemplateParams{ID: id, Type: t, Name: name, Body: body})
		if nameClash(e) {
			return editable{}, nameTaken(t, name)
		}
		if e != nil {
			return editable{}, fmt.Errorf("create template: %w", e)
		}
		d := Document{name, body, false}
		n, e := appendRevision(ctx, q, id, state{}, d, "created", actor, nil)
		if e != nil {
			return editable{}, e
		}
		return editable{TemplateDTO{id.String(), t, name, body, false, httpjson.ISO(at)}, n}, nil
	})
}
func (s *Store) update(ctx context.Context, id uuid.UUID, in edit, actor *Actor) (editable, error) {
	return write(ctx, s, func(q *sqlcgen.Queries) (editable, error) {
		st, e := locked(ctx, q, id)
		if e != nil {
			return editable{}, e
		}
		if e = expected(st, in.expected); e != nil {
			return editable{}, e
		}
		d := st.doc
		_, def := standard(id)
		if in.name != nil {
			if def && *in.name != "Default" {
				return editable{}, protected("keeps its name")
			}
			if !def && reserved(*in.name) {
				return editable{}, nameTaken(st.template.Type, *in.name)
			}
			d.Name = *in.name
		}
		if in.body == nil && (def || in.name == nil) {
			return editable{public(st.template), st.current}, nil
		}
		if in.body != nil {
			if e = validateBody(st.template.Type, *in.body); e != nil {
				return editable{}, e
			}
			d.Body = *in.body
		}
		d.IsBuiltIn = false
		return save(ctx, q, id, st, d, "updated", actor, nil)
	})
}
func (s *Store) remove(ctx context.Context, id uuid.UUID) error {
	if _, def := standard(id); def {
		return protected("is not deleted")
	}
	_, e := write(ctx, s, func(q *sqlcgen.Queries) (struct{}, error) {
		var out struct{}
		if _, err := locked(ctx, q, id); err != nil {
			return out, err
		}
		if err := q.DropActiveTemplate(ctx, id); err != nil {
			return out, fmt.Errorf("delete template: %w", err)
		}
		if err := q.DropTemplateHistory(ctx, id); err != nil {
			return out, fmt.Errorf("delete template history: %w", err)
		}
		return out, nil
	})
	return e
}
func (s *Store) restoreDefault(ctx context.Context, id uuid.UUID, n *int32, actor *Actor) (editable, error) {
	return write(ctx, s, func(q *sqlcgen.Queries) (editable, error) {
		st, e := locked(ctx, q, id)
		if e != nil {
			return editable{}, e
		}
		t, def := standard(id)
		if !def {
			return editable{}, &writeError{code: "TEMPLATE_NOT_DEFAULT", message: "only a Default template has a built-in body to restore"}
		}
		if e = expected(st, n); e != nil {
			return editable{}, e
		}
		if st.doc.IsBuiltIn {
			return editable{public(t), st.current}, nil
		}
		return save(ctx, q, id, st, document(t), "default_restored", actor, nil)
	})
}
func (s *Store) restore(ctx context.Context, id uuid.UUID, rev, n int32, actor *Actor) (editable, error) {
	return write(ctx, s, func(q *sqlcgen.Queries) (editable, error) {
		st, e := locked(ctx, q, id)
		if e != nil {
			return editable{}, e
		}
		if e = expected(st, &n); e != nil {
			return editable{}, e
		}
		d := st.doc
		if int64(rev) != st.current {
			r, e := q.TemplateRevisionAt(ctx, sqlcgen.TemplateRevisionAtParams{TemplateID: id, Revision: rev})
			if absent(e) {
				return editable{}, &missingRevision{current: &st.current}
			}
			if e != nil {
				return editable{}, fmt.Errorf("load template for restore: %w", e)
			}
			d = revisionDoc(r)
		}
		if httpjson.UTF16Length(d.Body) > maxBody {
			return editable{}, invalid("the stored template is larger than 256 KiB", 0, 0)
		}
		def, ok := standard(id)
		if ok && d.Name != "Default" {
			return editable{}, protected("keeps its name")
		}
		if !ok && reserved(d.Name) {
			return editable{}, nameTaken(st.template.Type, d.Name)
		}
		if e = validateBody(st.template.Type, d.Body); e != nil {
			var p *invalidTemplate
			if errors.As(e, &p) {
				return editable{}, invalid("the stored template does not pass current validation", p.line, p.column)
			}
			return editable{}, e
		}
		d.IsBuiltIn = ok && d.IsBuiltIn && d.Body == def.Body
		return save(ctx, q, id, st, d, "restored", actor, &rev)
	})
}
