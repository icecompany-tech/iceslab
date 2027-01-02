package hosts_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/hosts"
)

func TestFreshnessComparesStoredPollToMillisecondLinkStamp(t *testing.T) {
	url := os.Getenv("PANEL_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	f := newFake()
	// The link row changed at .123900. The JS Date passed back to SQL is .123000.
	f.host.LinkChangedAt = f.node.Add(123900 * time.Microsecond)
	cutoff := f.host.LinkChangedAt.Truncate(time.Millisecond)
	before, equal, after, never := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	f.users = []uuid.UUID{before, equal, after, never}
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_temp"
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		if _, err := c.Exec(ctx, "CREATE TEMP TABLE subscription_request_history (user_id uuid, requested_at timestamptz(6))"); err != nil {
			return err
		}
		_, err := c.Exec(ctx, `INSERT INTO pg_temp.subscription_request_history VALUES ($1, $2), ($3, $4), ($5, $6)`,
			before, cutoff.Add(-time.Microsecond), equal, cutoff, after, cutoff.Add(time.Microsecond))
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	got, err := hosts.New(f, f, f, f, delivery.NewFetches(pool)).Freshness(t.Context(), f.host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ConfigChangedAt != "2026-11-01T10:00:00.123Z" || got.Total != 4 || got.Current != 1 || got.Stale != 3 || got.NeverFetched != 1 {
		t.Fatalf("unexpected freshness at %s: %+v", cutoff, got)
	}
}
