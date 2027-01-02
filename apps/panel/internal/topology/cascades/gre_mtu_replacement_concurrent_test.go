package cascades

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGREMTUReplacementConcurrentDisableDeleteNoResurrectionPostgres is an
// external transfer candidate. It deliberately holds the cascade row lock
// while a replacement transaction is already waiting on the same row. The
// disabling/deleting transaction then commits the tombstone first; the
// replacement must re-read the committed state and must not recreate 1410-MTU
// material from the stale 1400-MTU snapshot.
func TestGREMTUReplacementConcurrentDisableDeleteNoResurrectionPostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `
CREATE TABLE cascade_hops(id uuid, cascade_id uuid, node_id uuid, position integer, entry_protocol text, link_protocol text);
CREATE TABLE cascade_positions(id uuid, cascade_id uuid, position integer, entry_protocol text, link_protocol text, link_params jsonb);
CREATE TABLE cascade_position_nodes(position_id uuid, node_id uuid);
CREATE TABLE cascade_directions(id uuid, cascade_id uuid, tag integer, country_code text, outbound_id uuid, link_protocol text, link_params jsonb, link_port integer);
CREATE TABLE cascade_direction_nodes(direction_id uuid, node_id uuid);
CREATE TABLE cascade_links(cascade_id uuid, from_node_id uuid, to_node_id uuid, "index" integer, port integer);
`)
	if err != nil {
		t.Fatal(err)
	}

	for _, action := range []string{"disable", "delete"} {
		t.Run(action, func(t *testing.T) {
			cascade, from, to := uuid.New(), uuid.New(), uuid.New()
			var version time.Time
			if err := db.QueryRow(ctx, "INSERT INTO cascades (id, name) VALUES ($1, $2) RETURNING updated_at", cascade, cascade.String()).Scan(&version); err != nil {
				t.Fatal(err)
			}
			w := NewWriter(db, WriterDependencies{})
			intent := GREPairIntent{From: from, To: to, FromOuter: netip.MustParseAddr("198.51.100.10"), ToOuter: netip.MustParseAddr("198.51.100.11"), MTU: 1400}
			before, err := w.ReconcileGREMaterials(ctx, cascade, version, nil, []GREPairIntent{intent})
			if err != nil || len(before) != 1 {
				t.Fatalf("reserve old material: %v", err)
			}

			gateConn, err := db.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gateConn.Release)
			gate, err := gateConn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.Background())
			if _, err := gate.Exec(ctx, "SELECT id FROM cascades WHERE id=$1 FOR UPDATE", cascade); err != nil {
				t.Fatal(err)
			}

			replacementDone := make(chan error, 1)
			go func() {
				_, replaceErr := w.ReconcileGREMaterials(ctx, cascade, version, before, []GREPairIntent{{From: from, To: to, FromOuter: intent.FromOuter, ToOuter: intent.ToOuter, MTU: 1410}})
				replacementDone <- replaceErr
			}()
			waitForGRECascadeLock(t, db, replacementDone)

			if _, err := gate.Exec(ctx, "UPDATE panel.gre_links SET revision=revision+1, withdrawn=true WHERE cascade_id=$1 AND NOT withdrawn", cascade); err != nil {
				t.Fatal(err)
			}
			if action == "disable" {
				if _, err := gate.Exec(ctx, "UPDATE cascades SET enabled=false WHERE id=$1", cascade); err != nil {
					t.Fatal(err)
				}
			} else if _, err := gate.Exec(ctx, "DELETE FROM cascades WHERE id=$1", cascade); err != nil {
				t.Fatal(err)
			}
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-replacementDone; err == nil {
				t.Fatal("replacement won the lock race")
			} else if action == "disable" && !errors.Is(err, ErrInvalidWrite) && !errors.Is(err, ErrGREMaterialChanged) {
				t.Fatalf("disable returned an unrelated error: %v", err)
			} else if action == "delete" && !errors.Is(err, ErrNoRow) {
				t.Fatalf("delete returned an unrelated error: %v", err)
			}

			var withdrawn bool
			var mtu int32
			if err := db.QueryRow(ctx, "SELECT withdrawn, mtu FROM panel.gre_links WHERE cascade_id=$1", cascade).Scan(&withdrawn, &mtu); err != nil {
				t.Fatal(err)
			}
			if !withdrawn || mtu != 1400 {
				t.Fatalf("stale replacement resurrected: withdrawn=%t mtu=%d", withdrawn, mtu)
			}
		})
	}
}

func waitForGRECascadeLock(t *testing.T, db *pgxpool.Pool, done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for {
		select {
		case err := <-done:
			t.Fatalf("replacement did not block on the cascade lock: %v", err)
		default:
		}
		var waiting bool
		if err := db.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM pg_stat_activity
  WHERE pid <> pg_backend_pid() AND wait_event_type='Lock' AND query LIKE '%FROM cascades%FOR UPDATE%'
)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("replacement never became a blocked PostgreSQL transaction")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
