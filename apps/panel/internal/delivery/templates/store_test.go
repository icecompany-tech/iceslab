package templates

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"strings"
	"testing"
	"time"
)

// The production tables are read only for their schema. Every test writes fixtures
// into its own private schema and discards that schema when finished.
func fixture(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	master, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("open fixture database")
	}
	t.Cleanup(master.Close)
	schema := "tmpl_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, e = master.Exec(ctx, "CREATE SCHEMA "+quoted); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if _, e := master.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE"); e != nil {
			t.Error(e)
		}
	})
	for _, n := range []string{"subscription_templates", "subscription_template_revisions", "subscription_template_checks"} {
		if _, e := master.Exec(ctx, fmt.Sprintf("CREATE TABLE %s.%s (LIKE public.%s INCLUDING ALL)", quoted, n, n)); e != nil {
			t.Fatal(e)
		}
	}
	// LIKE generates a new name for the copied unique index. Production migrations name it explicitly.
	if _, e = master.Exec(ctx, "ALTER INDEX "+quoted+".subscription_templates_type_name_idx RENAME TO subscription_templates_type_name_key"); e != nil {
		t.Fatal(e)
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal("parse fixture config")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal("open isolated schema")
	}
	t.Cleanup(db.Close)
	return New(db), db
}
func TestCatalogAndHistoryOnPostgreSQL(t *testing.T) {
	s, db := fixture(t)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	got, e := s.List(ctx)
	if e != nil || len(got) != 6 {
		t.Fatalf("builtin catalog: %v, %d", e, len(got))
	}
	for i, d := range defaults() {
		if got[i] != d || !d.IsBuiltIn || d.LastCheck != nil {
			t.Fatal("default changed")
		}
	}
	u := uuid.New()
	d := got[3]
	def := uuid.MustParse(d.ID)
	hist, e := s.History(ctx, def, nil)
	if e != nil || hist.CurrentRevision != 1 || len(hist.Revisions) != 1 || hist.Revisions[0].Kind != "baseline" || hist.Revisions[0].Actor != nil {
		t.Fatal("virtual baseline", e)
	}
	now := time.Date(2026, 1, 1, 0, 0, 1, 123987000, time.UTC)
	exec("INSERT INTO subscription_templates(id,type,name,body,updated_at) VALUES ($1,'singbox','Default','edited',$3),($2,'singbox','Custom','current',$3)", def, u, now)
	exec("INSERT INTO subscription_template_checks(type,body_hash,ok,checked_at) VALUES ('singbox',encode(sha256(convert_to('edited','UTF8')),'hex'),null,now()),('singbox',encode(sha256(convert_to('current','UTF8')),'hex'),false,now())")
	exec("INSERT INTO subscription_template_revisions(template_id,revision,kind,actor_type,actor_name,restored_from,name,body,is_built_in,created_at) SELECT $1,i,'updated','admin','fixture',null,'Custom','old-'||i,false,$2 FROM generate_series(1,31) i", u, now)
	got, e = s.List(ctx)
	if e != nil || len(got) != 7 {
		t.Fatal("edited catalog", e)
	}
	if got[3].ID != d.ID || got[3].Body != "edited" || got[3].IsBuiltIn || !got[3].IsDefault || got[3].LastCheck == nil || got[3].LastCheck.OK != nil || got[3].UpdatedAt != "2026-01-01T00:00:01.123Z" {
		t.Fatal("edited default or nullable check")
	}
	if got[4].ID != u.String() || got[4].CurrentRevision != 32 || got[4].LastCheck == nil || got[4].LastCheck.OK == nil || *got[4].LastCheck.OK {
		t.Fatal("custom body badge or virtual revision")
	}
	hist, e = s.History(ctx, u, nil)
	if e != nil || hist.CurrentRevision != 32 || len(hist.Revisions) != 30 || hist.NextBefore == nil || *hist.NextBefore != 3 || hist.Revisions[0].Kind != "updated" || hist.Revisions[0].Actor != nil || hist.Revisions[1].Actor == nil || hist.Revisions[1].Actor.Name != "fixture" {
		t.Fatal("history first page", e)
	}
	before := int32(*hist.NextBefore)
	tail, e := s.History(ctx, u, &before)
	if e != nil || len(tail.Revisions) != 2 || tail.Revisions[0].Number != 2 || tail.Revisions[1].Number != 1 || tail.NextBefore != nil {
		t.Fatal("history next page", e)
	}
	diff, e := s.Diff(ctx, u, 31)
	if e != nil || diff.Before.Body != "current" || diff.After.Body != "old-31" || diff.CurrentRevision != 32 {
		t.Fatal("diff direction", e)
	}
	diff, e = s.Diff(ctx, u, 32)
	if e != nil || diff.Before != diff.After {
		t.Fatal("diff virtual current", e)
	}
	exec("INSERT INTO subscription_template_revisions(template_id,revision,kind,name,body,is_built_in) VALUES ($1,8,'updated','Default','edited',false)", def)
	exec("DELETE FROM subscription_templates WHERE id=$1", def)
	hist, e = s.History(ctx, def, nil)
	if e != nil || hist.CurrentRevision != 9 || hist.Revisions[0].Kind != "builtin_updated" || !hist.Revisions[0].IsBuiltIn {
		t.Fatal("returned code default", e)
	}
	exec("DELETE FROM subscription_templates WHERE id=$1", u)
	if _, e = s.History(ctx, u, nil); e == nil {
		t.Fatal("orphan revisions exposed after template removal")
	}
}
