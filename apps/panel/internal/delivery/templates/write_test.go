package templates

import (
	"errors"
	"github.com/google/uuid"
	"testing"
)

func TestRevisionWrites(t *testing.T) {
	s, db := fixture(t)
	ctx := t.Context()
	admin := &Actor{Type: "admin", Name: "fixture editor"}
	ecode := func(e error, code string) {
		t.Helper()
		var w *writeError
		if !errors.As(e, &w) || w.code != code {
			t.Fatalf("want %s, got %v", code, e)
		}
	}
	a, e := s.create(ctx, "singbox", "Original", "{}", admin)
	if e != nil || a.CurrentRevision != 1 {
		t.Fatalf("create: %v", e)
	}
	id := uuid.MustParse(a.ID)
	_, e = s.create(ctx, "singbox", "  DEFAULT ", "{}", nil)
	ecode(e, "TEMPLATE_NAME_TAKEN")
	_, e = s.create(ctx, "singbox", "Original", "{}", nil)
	ecode(e, "TEMPLATE_NAME_TAKEN")
	unchanged, e := s.update(ctx, id, edit{expected: new(int32(1))}, admin)
	if e != nil || unchanged != a {
		t.Fatalf("noop: %v", e)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, n := range []string{"Candidate one", "Candidate two"} {
		go func() {
			<-start
			_, err := s.update(ctx, id, edit{name: &n, expected: new(int32(1))}, admin)
			results <- err
		}()
	}
	close(start)
	x, y := <-results, <-results
	if x == nil {
		x, y = y, x
	}
	if y != nil {
		t.Fatal("both concurrent edits failed", x, y)
	}
	ecode(x, "TEMPLATE_REVISION_CONFLICT")
	restored, e := s.restore(ctx, id, 1, 2, admin)
	if e != nil || restored.Name != "Original" || restored.CurrentRevision != 3 {
		t.Fatalf("history restore: %v", e)
	}
	h, e := s.History(ctx, id, nil)
	if e != nil || len(h.Revisions) != 3 || h.Revisions[0].Kind != "restored" || h.Revisions[0].RestoredFrom == nil || *h.Revisions[0].RestoredFrom != 1 || h.Revisions[0].Actor == nil || *h.Revisions[0].Actor != *admin {
		t.Fatalf("bad revision metadata: %v", e)
	}
	_, e = s.restoreDefault(ctx, id, nil, admin)
	ecode(e, "TEMPLATE_NOT_DEFAULT")
	builtin := defaults()[0]
	def := uuid.MustParse(builtin.ID)
	_, e = s.update(ctx, def, edit{name: new("renamed")}, admin)
	ecode(e, "TEMPLATE_DEFAULT_PROTECTED")
	e = s.remove(ctx, def)
	ecode(e, "TEMPLATE_DEFAULT_PROTECTED")
	override, e := s.update(ctx, def, edit{body: new("{}"), expected: new(int32(1))}, admin)
	if e != nil || override.CurrentRevision != 2 {
		t.Fatal("override builtin", e)
	}
	old, e := s.restoreDefault(ctx, def, new(int32(2)), admin)
	if e != nil || old.Body != builtin.Body || old.CurrentRevision != 3 {
		t.Fatal("restore builtin", e)
	}
	_, e = s.restoreDefault(ctx, def, new(int32(2)), admin)
	ecode(e, "TEMPLATE_REVISION_CONFLICT")
	again, e := s.restoreDefault(ctx, def, nil, admin)
	if e != nil || again != old {
		t.Fatal("idempotent restore default", e)
	}
	_, e = db.Exec(ctx, "ALTER TABLE subscription_template_revisions ADD CHECK (kind <> 'updated') NOT VALID")
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.update(ctx, id, edit{name: new("rolled back")}, admin)
	if e == nil {
		t.Fatal("expected history constraint failure")
	}
	h, e = s.History(ctx, id, nil)
	if e != nil || h.CurrentRevision != 3 {
		t.Fatal("partial update", e)
	}
	d, e := s.Diff(ctx, id, 3)
	if e != nil || d.Before.Name != "Original" {
		t.Fatal("active row was changed", e)
	}
	if e = s.remove(ctx, id); e != nil {
		t.Fatal(e)
	}
	var n int
	if e = db.QueryRow(ctx, "SELECT count(*) FROM subscription_template_revisions WHERE template_id=$1", id).Scan(&n); e != nil || n != 0 {
		t.Fatal("orphan history", n, e)
	}
	_, e = s.update(ctx, id, edit{}, admin)
	ecode(e, "NOT_FOUND")
}
func TestTemplateDraftValidation(t *testing.T) {
	for _, d := range defaults() {
		if e := validateBody(d.Type, d.Body); e != nil {
			t.Fatalf("builtin %s: %v", d.Type, e)
		}
	}
	for _, row := range []struct {
		body string
		typ  *string
		want string
		code bool
	}{
		{"{}", nil, "", true}, {`{"outbounds":[{"type":"direct"}]}`, nil, "singbox", true}, {`{"Outbounds":[{"type":"direct"}]}`, nil, "", true},
		{"proxies: []\n", new("stash"), "stash", true}, {"proxies: []\n", new("singbox"), "", false}, {"a: 1\na: 2\n", nil, "", false},
		{"iceslab:\n  unknown: true\n", nil, "", false}, {"[]", new("xray-json-array"), "", false}, {`{"iceslab":{"includeHiddenHosts":false}}`, nil, "", true},
	} {
		d, e := importDraft(row.body, row.typ)
		if row.code != (e == nil) {
			t.Fatalf("validation %q: %v", row.body, e)
		}
		if e != nil {
			continue
		}
		got := ""
		if d.Type != nil {
			got = *d.Type
		}
		if got != row.want || d.Body != row.body {
			t.Fatalf("recognition: %q %q", got, row.want)
		}
	}
}
