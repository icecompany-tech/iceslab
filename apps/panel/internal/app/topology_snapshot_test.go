package app

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A concurrent commit gets a transaction ID; no application tables are needed.
// The open topology snapshot cannot see that commit, while the next request can.
func TestTopologySnapshotAcrossConcurrentCommit(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	cfg.MinConns, cfg.MaxConns = 0, 2
	ctx := t.Context()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open the test pool")
	}
	defer pool.Close()
	var xid string
	visible := "SELECT pg_visible_in_snapshot($1::text::xid8, pg_current_snapshot())"
	seen, err := topologySnapshot(ctx, pool, func(tx pgx.Tx) (bool, error) {
		var snapshot string
		var readOnly bool
		if err := tx.QueryRow(ctx, "SELECT pg_current_snapshot()::text, current_setting('transaction_read_only')::boolean").Scan(&snapshot, &readOnly); err != nil {
			return false, err
		}
		if !readOnly {
			t.Error("topology read opened a writable transaction")
		}
		if err := pool.QueryRow(ctx, "SELECT pg_current_xact_id()::text").Scan(&xid); err != nil {
			return false, err
		}
		var seen bool
		err := tx.QueryRow(ctx, visible, xid).Scan(&seen)
		return seen, err
	})
	if err != nil || seen {
		t.Fatalf("concurrent commit visible inside snapshot = %t, err = %v", seen, err)
	}
	if err := pool.QueryRow(ctx, visible, xid).Scan(&seen); err != nil || !seen {
		t.Fatalf("commit visible on the next read = %t, err = %v", seen, err)
	}
}
