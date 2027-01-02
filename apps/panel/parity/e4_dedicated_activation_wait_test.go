package parity_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkDedicatedActivationWait(t *testing.T, f productAccessOperator, node uuid.UUID, key string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cleanupCancel()

	var originalObserved time.Time
	if err := f.pool.QueryRow(ctx, "SELECT observed_at FROM panel.node_address_inventory WHERE node_id=$1", node).Scan(&originalObserved); err != nil {
		t.Fatal("read original inventory observation", err)
	}
	restored := false
	defer func() {
		if !restored {
			_, _ = f.pool.Exec(cleanupCtx, "UPDATE panel.node_address_inventory SET observed_at=$1 WHERE node_id=$2", originalObserved, node)
		}
	}()

	var state string
	if err := f.pool.QueryRow(ctx, "SELECT state FROM panel.exit_leases WHERE operation_key=$1 AND node_id=$2", key, node.String()).Scan(&state); err != nil {
		t.Fatal("read reserved dedicated lease", err)
	}
	if state != string(exitrights.LeaseReserved) {
		t.Fatalf("dedicated lease state=%s, want reserved", state)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE panel.node_address_inventory
SET observed_at=clock_timestamp()-interval '118.5 seconds' WHERE node_id=$1`, node); err != nil {
		t.Fatal("age inventory observation", err)
	}
	var staleObserved time.Time
	if err := f.pool.QueryRow(ctx, "SELECT observed_at FROM panel.node_address_inventory WHERE node_id=$1", node).Scan(&staleObserved); err != nil {
		t.Fatal("read aged inventory observation", err)
	}
	retirementDeadline := staleObserved.Add(2 * time.Minute)

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin inventory holder transaction", err)
	}
	defer func() { _ = holder.Rollback(cleanupCtx) }()
	var lockedNode uuid.UUID
	if err := holder.QueryRow(ctx, `SELECT node_id FROM panel.node_address_inventory
WHERE node_id=$1 FOR UPDATE`, node).Scan(&lockedNode); err != nil {
		t.Fatal("hold inventory row", err)
	}
	if lockedNode != node {
		t.Fatal("inventory lock returned a different node")
	}

	result := make(chan error, 1)
	go func() {
		updater, beginErr := f.pool.Begin(ctx)
		if beginErr != nil {
			result <- beginErr
			return
		}
		_, updateErr := updater.Exec(ctx, "UPDATE panel.exit_leases SET state='applying' WHERE operation_key=$1 AND node_id=$2", key, node.String())
		_ = updater.Rollback(cleanupCtx)
		result <- updateErr
	}()
	blocked := waitForHostSelectionBlock(ctx, f, int(holder.Conn().PgConn().PID()))
	expired := blocked && waitDedicatedActivationPGClock(ctx, f, retirementDeadline)
	if !blocked || !expired {
		releaseErr := holder.Rollback(cleanupCtx)
		cancel()
		var updateErr error
		select {
		case updateErr = <-result:
		case <-cleanupCtx.Done():
			updateErr = context.DeadlineExceeded
		}
		if releaseErr != nil {
			t.Fatal("release inventory holder", releaseErr)
		}
		if !blocked {
			t.Fatalf("activation update did not block on the held inventory row: %v", updateErr)
		}
		t.Fatalf("inventory freshness did not expire on the PostgreSQL clock: %v", updateErr)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal("release inventory holder", err)
	}
	updateErr := <-result
	var pgErr *pgconn.PgError
	if !errors.As(updateErr, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "dedicated_node_retirement_required" {
		t.Fatalf("activation after inventory expiry returned the wrong error: %v", updateErr)
	}

	if _, err := f.pool.Exec(cleanupCtx, "UPDATE panel.node_address_inventory SET observed_at=$1 WHERE node_id=$2", originalObserved, node); err != nil {
		t.Fatal("restore inventory observation", err)
	}
	restored = true
	if err := f.pool.QueryRow(ctx, "SELECT state FROM panel.exit_leases WHERE operation_key=$1 AND node_id=$2", key, node.String()).Scan(&state); err != nil {
		t.Fatal("read lease after activation rollback", err)
	}
	var gotObserved time.Time
	if err := f.pool.QueryRow(ctx, "SELECT observed_at FROM panel.node_address_inventory WHERE node_id=$1", node).Scan(&gotObserved); err != nil {
		t.Fatal("read inventory after activation rollback", err)
	}
	if state != string(exitrights.LeaseReserved) || !gotObserved.Equal(originalObserved) {
		t.Fatal("activation wait corrupted the reserved lease or inventory observation")
	}
}

func waitDedicatedActivationPGClock(ctx context.Context, f productAccessOperator, deadline time.Time) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var expired bool
		if err := f.pool.QueryRow(ctx, "SELECT clock_timestamp() >= $1", deadline).Scan(&expired); err == nil && expired {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}
