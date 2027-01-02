package app

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/overview/sqlcgen"
	subs "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/overview/sqlcgen"
	users "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

func TestOverviewPresenceMatchesUsersWithoutTraffic(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect to presence fixture database")
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET LOCAL search_path TO pg_temp")
	for _, table := range []string{"users", "user_traffic", "group_members"} {
		exec("CREATE TEMP TABLE " + table + " AS TABLE public." + table + " WITH NO DATA")
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-5 * time.Minute)
	today := now.Truncate(24 * time.Hour)
	week := now.AddDate(0, 0, -7)
	for _, fixture := range []struct {
		name    string
		traffic bool
		last    *time.Time
		deleted *time.Time
	}{
		{name: "missing"},
		{name: "never", traffic: true},
		{name: "offline", traffic: true, last: new(today.Add(-time.Hour))},
		{name: "boundary", traffic: true, last: &cutoff},
		{name: "online", traffic: true, last: new(cutoff.Add(time.Millisecond))},
		{name: "deleted-missing", deleted: &now},
		{name: "deleted-never", traffic: true, deleted: &now},
		{name: "deleted-online", traffic: true, last: &now, deleted: &now},
	} {
		id := uuid.New()
		exec(`INSERT INTO users (id,short_id,username,status,traffic_limit_strategy,subscription_token,enabled_protocols,created_at,updated_at,deleted_at)
			VALUES ($1,$2,$2,'active','no_reset','fixture','[]',$3,$3,$4)`, id, fixture.name, now, fixture.deleted)
		if fixture.traffic {
			exec("INSERT INTO user_traffic (user_id,online_at) VALUES ($1,$2)", id, fixture.last)
		}
	}
	deleted, err := subs.New(tx).DeletedIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := meter.New(tx).Online(ctx, meter.OnlineParams{Cutoff: cutoff, Today: today, Week: week, DeletedIds: deleted})
	if err != nil {
		t.Fatal(err)
	}
	for _, cohort := range []struct {
		name   string
		filter users.UserCountParams
		want   int32
	}{
		{name: "never", filter: users.UserCountParams{NeverOnline: true}, want: 2},
		{name: "offline", filter: users.UserCountParams{OfflineBefore: &cutoff}, want: 2},
		{name: "online", filter: users.UserCountParams{OnlineSince: &cutoff}, want: 1},
	} {
		if got, err := users.New(tx).UserCount(ctx, cohort.filter); err != nil || got != cohort.want {
			t.Fatalf("Users %s count=%d, want %d (err=%v)", cohort.name, got, cohort.want, err)
		}
	}
	want := meter.OnlineRow{OnlineNow: 1, OnlineToday: 2, OnlineThisWeek: 3, NeverOnline: 2}
	if counts != want {
		t.Fatalf("Overview presence counts=%+v, want %+v", counts, want)
	}
}
