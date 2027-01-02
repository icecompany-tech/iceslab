package templates

import (
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"os"
	"testing"
)

func TestYAMLParsingAgainstFastify(t *testing.T) {
	raw, e := os.ReadFile("testdata/yaml-parity.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		Body, Message string
		OK            bool
		Line, Column  int
	}
	if e = json.Unmarshal(raw, &cases); e != nil {
		t.Fatal(e)
	}
	for _, c := range cases {
		e = validateBody("mihomo", c.Body)
		var bad *invalidTemplate
		if c.OK {
			if e != nil {
				t.Errorf("%q: %v", c.Body, e)
			}
		} else if !errors.As(e, &bad) || bad.Error() != c.Message || bad.line != c.Line || bad.column != c.Column {
			t.Errorf("%q: got %v, want %s (%d,%d)", c.Body, e, c.Message, c.Line, c.Column)
		}
	}
}
func TestYAMLCreateAndUpdateOnPostgreSQL(t *testing.T) {
	s, db := fixture(t)
	ctx := t.Context()
	const invalid = "1: original\n01: duplicate\n"
	const alias = "value: *missing\n"
	if _, e := s.create(ctx, "mihomo", "Rejected", invalid, nil); e == nil {
		t.Fatal("created a duplicate map key")
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if e := db.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	if count("subscription_templates") != 0 || count("subscription_template_revisions") != 0 {
		t.Fatal("refused create changed database")
	}
	made, e := s.create(ctx, "mihomo", "Reference", alias, nil)
	if e != nil || made.CurrentRevision != 1 {
		t.Fatal("create with saved alias", e)
	}
	id := uuid.MustParse(made.ID)
	if _, e = s.update(ctx, id, edit{body: new(invalid), expected: new(int32(1))}, nil); e == nil {
		t.Fatal("saved duplicate numeric keys")
	}
	d, e := s.Diff(ctx, id, 1)
	if e != nil || d.CurrentRevision != 1 || d.Before.Body != alias || d.After.Body != alias || count("subscription_template_revisions") != 1 {
		t.Fatal("refused update changed body or history", e)
	}
	text := "nested: [*other]"
	out, e := s.update(ctx, id, edit{body: &text, expected: new(int32(1))}, nil)
	if e != nil || out.CurrentRevision != 2 || out.Body != text {
		t.Fatal("update containing alias", e)
	}
}
