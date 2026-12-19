package contract

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract/sqlcgen"
)

func TestRulePriorityTiesUseCreationTimeThenID(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `CREATE TEMP TABLE subscription_response_rules (
		id uuid, name text, ua_pattern text, format text, template_name text,
		enabled boolean, priority int, created_at timestamptz
	);
	SET LOCAL search_path TO pg_temp;
	INSERT INTO subscription_response_rules VALUES
		('00000000-0000-4000-8000-000000000002','later','^App','mihomo',NULL,true,5,'2026-11-02'),
		('00000000-0000-4000-8000-000000000003','largest ID','^App','plain',NULL,true,5,'2026-11-01'),
		('00000000-0000-4000-8000-000000000001','first','^App','singbox',NULL,true,5,'2026-11-01')`)
	if err != nil {
		t.Fatal(err)
	}
	r := &Requests{store: &store{queries: sqlcgen.New(tx)}}
	ua := "App/1"
	match, err := r.Match(ctx, &ua)
	if err != nil || match == nil || match.Name != "first" || match.Format != "singbox" {
		t.Fatalf("matching tied rules: %v, %v", match, err)
	}
}
