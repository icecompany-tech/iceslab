package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSampleAgainstFastify(t *testing.T) {
	t.Setenv("XRAY_BIN", "")
	t.Setenv("SINGBOX_BIN", "")
	for _, d := range defaults() {
		t.Run(d.Type, func(t *testing.T) {
			want, e := os.ReadFile(filepath.Join("testdata", d.Type+".sample"))
			if e != nil {
				t.Fatal(e)
			}
			got, e := checkSample(t.Context(), d.Type, d.Body)
			if e != nil {
				t.Fatal(e)
			}
			// Git can check out text fixtures with CRLF; Fastify emitted LF.
			want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n"))
			if string(want) != got.Rendered {
				diff := 0
				for diff < len(want) && diff < len(got.Rendered) && want[diff] == got.Rendered[diff] {
					diff++
				}
				t.Fatalf("sample differs at %d: want %q, got %q (lengths %d, %d)", diff, want[diff:min(len(want), diff+50)], got.Rendered[diff:min(len(got.Rendered), diff+50)], len(want), len(got.Rendered))
			}
			if got.OK != nil || got.Check.OK != nil || len(got.Warnings) != 0 {
				t.Fatalf("unexpected warnings or verdict: %v %v", got.Warnings, got.Check)
			}
		})
	}
	for _, typ := range []string{"mihomo", "singbox"} {
		got, e := checkSample(t.Context(), typ, "{}")
		if e != nil || got.OK == nil || *got.OK || got.Check.OK != nil || len(got.Warnings) == 0 {
			t.Fatalf("empty frame %s: %v", typ, e)
		}
	}
}
func TestPreviewAndBadgesOnPostgreSQL(t *testing.T) {
	s, db := fixture(t)
	ctx := t.Context()
	def := defaults()[0]
	id := uuid.MustParse(def.ID)
	got, e := s.preview(ctx, id)
	if e != nil || got.CurrentRevision != 1 || got.Rendered == "" {
		t.Fatalf("builtin preview: %v", e)
	}
	made, e := s.create(ctx, def.Type, "Active", "{}", nil)
	if e != nil {
		t.Fatal(e)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if e = s.badge(ctx, def.Type, def.Body, nil, at); e != nil {
		t.Fatal(e)
	}
	if e = s.badge(ctx, def.Type, made.Body, new(false), at); e != nil {
		t.Fatal(e)
	}
	if e = s.badge(ctx, def.Type, made.Body, new(true), at.Add(-time.Minute)); e != nil {
		t.Fatal(e)
	}
	for i := range 68 {
		if e = s.badge(ctx, def.Type, fmt.Sprintf("draft-%d", i), new(true), at.Add(time.Duration(i)*time.Second)); e != nil {
			t.Fatal(e)
		}
	}
	var count int
	if e = db.QueryRow(ctx, "SELECT count(*) FROM subscription_template_checks WHERE type=$1", def.Type).Scan(&count); e != nil || count != 66 {
		t.Fatalf("retained %d: %v", count, e)
	}
	catalog, e := s.List(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, tplt := range catalog {
		if tplt.ID == made.ID && (tplt.LastCheck == nil || tplt.LastCheck.OK == nil || *tplt.LastCheck.OK) {
			t.Fatal("active badge lost or out-of-order write accepted")
		}
		if tplt.ID == def.ID && (tplt.LastCheck == nil || tplt.LastCheck.OK != nil) {
			t.Fatal("unchecked builtin dropped")
		}
	}
	if _, e = s.preview(ctx, uuid.New()); e == nil {
		t.Fatal("unknown preview returned")
	}
	same, e := s.preview(ctx, uuid.MustParse(made.ID))
	if e != nil || same.CurrentRevision != 1 {
		t.Fatal("saved frame preview", e)
	}
}
func TestCoreUnavailable(t *testing.T) {
	t.Setenv("XRAY_BIN", filepath.Join(t.TempDir(), "not-installed"))
	v, interrupted, e := checkCore(context.Background(), "xray-json", []json.RawMessage{json.RawMessage("{}")})
	if e != nil || v.OK != nil || !interrupted {
		t.Fatal("core start failure marked checked", v, e)
	}
	out := &limitedOutput{}
	buf := bytes.Repeat([]byte{'x'}, (1<<20)+7)
	n, e := out.Write(buf)
	if n != len(buf) || e != nil || out.buf.Len() != 1<<20 || !out.overflow {
		t.Fatal("core diagnostics not bounded")
	}
}
