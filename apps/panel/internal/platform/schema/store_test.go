package schema_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

// A database nobody else uses: this test drops the schema panel.
func testDatabase(t *testing.T) string {
	t.Helper()
	u := os.Getenv("PANEL_TEST_DATABASE_URL")
	if u == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is not set in CI")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	return u
}

func TestUpMakesTheSchemaAndOneVersionTablePerModuleAndNothingElse(t *testing.T) {
	u := testDatabase(t)
	ctx := context.Background()
	db, err := sql.Open("pgx", u)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS panel CASCADE`); err != nil {
		t.Fatal(err)
	}
	publicTables := func() int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := publicTables()

	for range 2 { // the second start finds nothing to do
		if err := schema.Up(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	var comment sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT obj_description('panel'::regnamespace)`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	if !comment.Valid || comment.String == "" {
		t.Fatal("the first migration did not run")
	}
	var applied int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM panel.goose_platform WHERE version_id = 1 AND is_applied`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("version 1 applied %d times", applied)
	}
	if after := publicTables(); after != before {
		t.Fatalf("public went from %d tables to %d: it is Prisma's", before, after)
	}
}
