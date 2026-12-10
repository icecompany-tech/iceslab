package users

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

// Only the installed column definitions are read. All rows live in pg_temp.
func TestRosterPagesAndPresenceInPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("cannot connect to the test database")
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET LOCAL search_path TO pg_temp")
	for _, table := range []string{"users", "user_traffic", "group_members"} {
		exec("CREATE TEMP TABLE " + table + " AS TABLE public." + table + " WITH NO DATA")
	}
	cutoff := now.Add(-onlineWindow)
	for i, name := range []string{"equal", "after", "never"} {
		id := uuid.New()
		exec(`INSERT INTO users (id,short_id,username,status,traffic_limit_strategy,subscription_token,enabled_protocols,created_at,updated_at)
			VALUES ($1,$2,$2,'active','no_reset','fixture','[]',now(),now())`, id, name)
		if name != "never" {
			exec("INSERT INTO user_traffic (user_id,online_at) VALUES ($1,$2)", id, cutoff.Add(time.Duration(i)*time.Microsecond))
		}
	}
	store := &DBStore{queries: sqlcgen.New(tx)}
	source := &fake{}
	r := New(store, source, source, source, source, kernel.FixedClock(now.Add(800*time.Microsecond)))
	for _, tc := range []struct{ online, want string }{{"online", "after"}, {"offline", "equal"}, {"never", "never"}} {
		f := Filter{Page: 1, Limit: 1, Sort: "username", Order: "asc", Online: tc.online}
		page, err := r.List(ctx, f)
		if err != nil || len(page.Users) != 1 || page.Total != 1 || page.Users[0].Username != tc.want {
			t.Fatalf("%s: wrong presence or count (%v)", tc.online, err)
		}
	}
	page, err := r.List(ctx, Filter{Page: 4294967297, Limit: 1, Sort: "username", Order: "asc"})
	if err != nil || len(page.Users) != 1 || page.Users[0].Username != "after" || page.Total != 3 || page.Page != 4294967297 || page.Limit != 1 {
		t.Errorf("large page differs from Prisma in selected row, total or metadata (%v)", err)
	}
}
