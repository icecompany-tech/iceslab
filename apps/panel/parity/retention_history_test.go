package parity_test

import (
	"context"
	"fmt"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/jackc/pgx/v5"
	"os"
	"testing"
	"time"
)

type retentionCase struct {
	table, col      string
	days            int
	prune           func(context.Context, pgx.Tx, time.Time) (int64, error)
	bootstrap, date bool
}

func checkRetention(t *testing.T, cases []retentionCase) {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PostgreSQL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("test database unavailable")
	}
	defer conn.Close(ctx)
	now := time.Date(2026, 12, 10, 13, 23, 45, 678123456, time.UTC)
	for _, c := range cases {
		t.Run(c.table, func(t *testing.T) {
			tx, e := conn.Begin(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback(ctx)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, e := tx.Exec(ctx, q, args...); e != nil {
					t.Fatal(e)
				}
			}
			extra := ""
			if c.bootstrap {
				extra = ",consumed_at"
			}
			exec(fmt.Sprintf("CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT %s%s FROM public.%s WITH NO DATA", c.table, c.col, extra, c.table))
			exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN marker text", c.table))
			exec("SET LOCAL TIME ZONE 'Pacific/Honolulu'")
			cutoff := now.Truncate(time.Millisecond).Add(-time.Duration(c.days) * 24 * time.Hour)
			step := time.Microsecond
			if c.date {
				cutoff = time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day(), 0, 0, 0, 0, time.UTC)
				step = 24 * time.Hour
			}
			for _, r := range []struct {
				name string
				at   time.Time
			}{{"old", cutoff.Add(-step)}, {"equal", cutoff}, {"new", cutoff.Add(step)}} {
				// The DATE column is a UTC calendar day, independent of the session.
				if c.date {
					exec(fmt.Sprintf("INSERT INTO %s(marker,%s) VALUES($1,$2::text::date)", c.table, c.col), r.name, r.at.Format("2006-01-02"))
				} else {
					exec(fmt.Sprintf("INSERT INTO %s(marker,%s) VALUES($1,$2)", c.table, c.col), r.name, r.at)
				}
			}
			want := int64(1)
			if c.bootstrap {
				exec("INSERT INTO node_bootstrap_tokens(marker,expires_at,consumed_at) VALUES('used',$1,$2)", now.Add(time.Hour), now)
				want++
			}
			got, e := c.prune(ctx, tx, now)
			if e != nil || got != want {
				t.Fatalf("removed %d, want %d: %v", got, want, e)
			}
			var markers []string
			if e = tx.QueryRow(ctx, "SELECT array_agg(marker ORDER BY marker) FROM "+c.table).Scan(&markers); e != nil || len(markers) != 2 || markers[0] != "equal" || markers[1] != "new" {
				t.Fatalf("remaining %v: %v", markers, e)
			}
			got, e = c.prune(ctx, tx, now)
			if e != nil || got != 0 {
				t.Fatalf("second pass: %d %v", got, e)
			}
		})
	}
}
func TestScheduledRetentionHistory(t *testing.T) {
	checkRetention(t, []retentionCase{
		{"subscription_request_history", "requested_at", 90, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return delivery.PruneSubscriptionRequests(ctx, tx, now)
		}, false, false},
		{"subscription_events", "created_at", 180, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return delivery.PruneSubscriptionEvents(ctx, tx, now)
		}, false, false},
		{"node_bootstrap_tokens", "expires_at", 0, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return fleet.PruneBootstrapTokens(ctx, tx, now)
		}, true, false},
		{"admin_audit_events", "at", 365, func(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
			return journal.PruneAdminAudit(ctx, tx, now)
		}, false, false},
	})
}
