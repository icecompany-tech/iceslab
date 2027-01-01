package schema

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"
)

// checkDedicatedClaimMigration is the T09f schema RED helper. The caller has
// already migrated the empty stand through provisioning version 21.
func checkDedicatedClaimMigration(t *testing.T, ctx context.Context, db *sql.DB, provider *goose.Provider) {
	t.Helper()
	if _, err := provider.UpTo(ctx, 22); err != nil {
		t.Fatalf("apply dedicated address claims migration: %v", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT panel.install_dedicated_address_hooks()"); err != nil {
		t.Fatalf("reinstall dedicated address hooks: %v", err)
	}
	if err := assertDedicatedClaimObjects(ctx, db, true); err != nil {
		t.Fatal(err)
	}

	node := uuid.New()
	insertDedicatedSchemaLease(t, ctx, db, node)
	var leaseID uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT id FROM panel.exit_leases WHERE node_id=$1 AND state<>'released'", node.String()).Scan(&leaseID); err != nil {
		t.Fatalf("read dedicated claim lease: %v", err)
	}
	var claims, fences int
	if err := db.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM panel.exit_lease_address_claims WHERE lease_id=$1 AND public_ip='1.1.1.1'::inet),
(SELECT count(*) FROM panel.exit_lease_ip_fences WHERE public_ip='1.1.1.1'::inet AND revision > 0)`, leaseID).Scan(&claims, &fences); err != nil {
		t.Fatalf("read dedicated claims and fences: %v", err)
	}
	if claims != 1 || fences != 1 {
		t.Fatalf("dedicated lease claims=%d fences=%d, want one of each", claims, fences)
	}

	if _, err := provider.Down(ctx); err == nil || !hasSQLState(err, "55000") {
		t.Fatalf("Down discarded a live dedicated claim lease or returned wrong SQLSTATE: %v", err)
	}
	if err := assertDedicatedClaimObjects(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM panel.exit_leases WHERE id=$1", leaseID); err != nil {
		t.Fatalf("delete own dedicated claim lease: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM panel.exit_lease_address_claims WHERE lease_id=$1`, leaseID).Scan(&claims); err != nil {
		t.Fatalf("read claims after own lease deletion: %v", err)
	}
	if claims != 0 {
		t.Fatalf("dedicated claims survived lease deletion: %d", claims)
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("clean Down after deleting dedicated claim lease: %v", err)
	}
	if err := assertDedicatedClaimObjects(ctx, db, false); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 22); err != nil {
		t.Fatalf("repeat UpTo22 after clean Down: %v", err)
	}
	if err := assertDedicatedClaimObjects(ctx, db, true); err != nil {
		t.Fatal(err)
	}

	mutationNode := uuid.New()
	insertDedicatedSchemaLease(t, ctx, db, mutationNode)
	var mutationLease uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT id FROM panel.exit_leases WHERE node_id=$1 AND state<>'released'", mutationNode.String()).Scan(&mutationLease); err != nil {
		t.Fatalf("read dedicated mutation lease: %v", err)
	}
	assertDedicatedClaimMutationRejected(t, ctx, db, mutationLease, "UPDATE panel.exit_leases SET resource_scope='personal' WHERE id=$1")
	assertDedicatedClaimMutationRejected(t, ctx, db, mutationLease, "UPDATE panel.exit_leases SET public_ip='8.8.8.8'::inet WHERE id=$1")
	if _, err := db.ExecContext(ctx, "DELETE FROM panel.exit_leases WHERE id=$1", mutationLease); err != nil {
		t.Fatalf("delete dedicated mutation lease: %v", err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM nodes WHERE id=$1", mutationNode); err != nil {
		t.Fatalf("delete dedicated mutation node: %v", err)
	}
}

func assertDedicatedClaimObjects(ctx context.Context, db *sql.DB, want bool) error {
	var claims, fences, installer bool
	if err := db.QueryRowContext(ctx, `SELECT
to_regclass('panel.exit_lease_address_claims') IS NOT NULL,
to_regclass('panel.exit_lease_ip_fences') IS NOT NULL,
to_regprocedure('panel.install_dedicated_address_hooks()') IS NOT NULL`).Scan(&claims, &fences, &installer); err != nil {
		return err
	}
	if claims != want || fences != want || installer != want {
		return errors.New("dedicated address claim migration left an unexpected object set")
	}
	return nil
}

func assertDedicatedClaimMutationRejected(t *testing.T, ctx context.Context, db *sql.DB, leaseID uuid.UUID, statement string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("begin dedicated claim mutation: ", err)
	}
	_, execErr := tx.ExecContext(ctx, statement, leaseID)
	if execErr != nil {
		_ = tx.Rollback()
		err = execErr
	} else {
		err = tx.Commit()
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "dedicated_claim_identity" {
		t.Fatalf("dedicated claim mutation returned %v, want 23514 dedicated_claim_identity", err)
	}
}
