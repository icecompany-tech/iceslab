package parity_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	ng "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

// Hold the same key as TryLockNativeGRE, on a separate PostgreSQL session.
// The transaction lock cannot outlive rollback, including on a failed assertion.
func holdABRecovery(t *testing.T, f productAccessOperator, got ng.Result) pgx.Tx {
	t.Helper()
	if f.abPanel == nil || os.Getenv(abInterruptEnv) != "1" {
		t.Fatal("AB busy mode")
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("AB busy begin")
	}
	var held bool
	if tx.QueryRow(f.ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('iceslab.nativegre:' || $1::uuid::text, 0))`, got.LinkID).Scan(&held) != nil || !held {
		releaseABRecovery(t, tx)
		t.Fatal("AB busy lock")
	}
	return tx
}

func releaseABRecovery(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if tx.Rollback(ctx) != nil {
		t.Fatal("AB busy rollback")
	}
}

// The first completed job must be a real skipped candidate, not an empty page.
// Check both the persisted journal and the packet path while still owning the key.
func checkABBusy(t *testing.T, f productAccessOperator, got ng.Result, after int64) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	for {
		var id int64
		var done, skipped, failed bool
		err := f.pool.QueryRow(ctx, `SELECT id,
    state='completed' AND attempt=1 AND attempted_at IS NOT NULL AND finalized_at IS NOT NULL,
    COALESCE(metadata->'output'='{"candidates":1,"busy":1}'::jsonb,false),
    state IN ('cancelled','retryable','discarded')
    FROM panel_scheduler.river_job WHERE id>$1 AND kind='native_gre_recovery' AND queue='native_gre_recovery' ORDER BY id LIMIT 1`, after).Scan(&id, &done, &skipped, &failed)
		if (err != nil && err != pgx.ErrNoRows) || failed {
			t.Fatal("AB busy first-job")
		}
		if done {
			if !skipped {
				t.Fatal("AB busy missing-proof")
			}
			checkABRouteJournal(t, f, got, ng.Applying, false, false)
			writeE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.busy"))
			waitE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.busy-probed"))
			checkABRouteJournal(t, f, got, ng.Applying, false, false)
			return id
		}
		select {
		case <-ctx.Done():
			t.Fatal("AB busy timeout")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// The delayed recovery outlives the original inventory. Require a rejection
// before reading both retained claims from the nodes' authenticated handlers.
func refreshABAfterBusy(t *testing.T, f productAccessOperator, agent *abRouteAgent, router *panelapp.AWGPeerRouter, route panelapp.AWGPeerRoute, old ng.Result) {
	t.Helper()
	ends := [2]wire.NativeGREEnd{route.Entry, route.Exit}
	for _, end := range ends {
		snapshot := agent.inventory[end.NodeID]
		if snapshot.Validate(end.NodeID, snapshot.ObservedAt) != nil {
			t.Fatal("AB busy initial-inventory")
		}
		if d := time.Until(snapshot.ObservedAt.Add(wire.NativeGREInventoryMaxAge)); d > 0 {
			select {
			case <-time.After(d):
			case <-f.ctx.Done():
				t.Fatal("AB busy clock")
			}
		}
	}
	if _, err := router.Apply(f.ctx, route, old); !errors.Is(err, wire.ErrNativeGREUnready) || len(agent.resumed) != 0 {
		t.Fatal("AB busy stale-preflight")
	}
	checkABRouteJournal(t, f, old, ng.Revoked, true, true)
	var fresh [2]wire.NativeGREInventory
	for i, end := range ends {
		snap, err := agent.transport.ReadInventory(f.ctx, end.NodeID)
		prev := agent.inventory[end.NodeID]
		if err != nil || !snap.NativeGREv1 || snap.Generation != end.Generation || snap.Validate(end.NodeID, time.Now()) != nil ||
			!snap.ObservedAt.After(prev.ObservedAt) || snap.Revision != "100" || len(snap.Managed) != 0 || len(snap.Retained) != 1 {
			t.Fatal("AB busy fresh-inventory")
		}
		claim := snap.Retained[0]
		if claim.LinkID != old.LinkID || claim.AttemptID != old.AttemptID || claim.Revision != old.Revision ||
			claim.PlanSHA256 != old.PlanSHA256 || claim.ActiveUntil != nil {
			t.Fatal("AB busy retained")
		}
		fresh[i] = snap
	}
	for _, snap := range fresh {
		agent.inventory[snap.NodeID] = snap
	}
	writeE4BridgeMarker(t, filepath.Join(f.abPanel.root, "ab-interrupted.refreshed"))
}
