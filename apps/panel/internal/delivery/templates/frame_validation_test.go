package templates

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestTemplateFrameSlots(t *testing.T) {
	for _, typ := range []string{"mihomo", "stash", "clash"} {
		for _, body := range []string{
			"proxies: wrong", "rules: {}", "proxy-groups: false",
			"proxy-groups: [{type: select}]", "proxy-providers: []",
			"proxy-providers: {one: false}", "proxies: [*missing]",
		} {
			var invalid *invalidTemplate
			if _, err := importDraft(body, &typ); !errors.As(err, &invalid) {
				t.Errorf("%s invalid frame imported: %q", typ, body)
			}
			if _, err := sampleText(typ, body); !errors.As(err, &invalid) {
				t.Errorf("%s invalid frame previewed: %q", typ, body)
			}
		}
		for _, body := range []string{
			"proxies: null\nrules: []", "proxy-providers: {}\nproxy-groups: []",
			"proxies: []\nproxy-groups: [{name: Main, type: select}]",
		} {
			if _, err := importDraft(body, &typ); err != nil {
				t.Errorf("%s valid frame refused: %v", typ, err)
			}
		}
	}
}

// Model an older revision accepted before frame validation was added.
func TestRestoreUnrenderableFrame(t *testing.T) {
	s, db := fixture(t)
	ctx := t.Context()
	first, err := s.create(ctx, "mihomo", "Restore frame", "proxies: null", nil)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(first.ID)
	const working = "proxies: []\nrules: []"
	if _, err := s.update(ctx, id, edit{body: new(working), expected: new(int32(1))}, nil); err != nil {
		t.Fatal(err)
	}
	tag, err := db.Exec(ctx, "UPDATE subscription_template_revisions SET body='proxy-groups: false' WHERE template_id=$1 AND revision=1", id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("seed legacy revision", err)
	}
	var bad *invalidTemplate
	if _, err := s.restore(ctx, id, 1, 2, nil); !errors.As(err, &bad) {
		t.Fatal("invalid revision restored", err)
	}
	diff, err := s.Diff(ctx, id, 2)
	if err != nil || diff.CurrentRevision != 2 || diff.Before.Body != working || diff.After.Body != working {
		t.Fatal("failed restore changed live template", err)
	}
	history, err := s.History(ctx, id, nil)
	if err != nil || len(history.Revisions) != 2 || history.CurrentRevision != 2 {
		t.Fatal("failed restore changed history", err)
	}
}
