package exitrights

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestVerifyAssignmentPostgres(t *testing.T) {
	const database = "iceslab_assignment_proof_test"
	dsn := os.Getenv("ICESLAB_ASSIGNMENT_PROOF_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_ASSIGNMENT_PROOF_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+database || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		t.Fatal("expected the dedicated loopback assignment proof database URL without options")
	}
	if port, err := strconv.Atoi(u.Port()); err != nil || port < 1 || port > 65535 {
		t.Fatal("expected an explicit loopback TCP port")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT inet_server_addr() = '127.0.0.1'::inet
		AND current_database() = $1 AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, database).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing to bootstrap a nonempty or unexpected assignment proof database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	for _, scope := range []Scope{ScopePersonal, ScopeDedicated} {
		t.Run(string(scope), func(t *testing.T) {
			verifyAssignmentLifecycle(t, ctx, pool, scope)
		})
	}
}

func verifyAssignmentLifecycle(t *testing.T, ctx context.Context, pool *pgxpool.Pool, scope Scope) {
	t.Helper()
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	store := newLeaseStoreAt(pool, now)
	user, product := uuid.New(), uuid.New()
	input := leaseTestInput(string(scope), user.String(), now)
	input.Candidate = testCandidate(string(scope), input.Request.PoolID, scope)
	input.Candidate.OwnerID = user.String()
	input.Request.Product = product.String()
	input.Request.ACL = ACL{PersonalProducts: boolSet(product.String())}
	if scope == ScopePersonal {
		input.Request.ACL.PersonalIDs = boolSet(input.Candidate.ID)
	} else {
		input.Request.ACL.DedicatedNodeIDs = boolSet(input.Candidate.NodeID)
	}
	lease, err := store.Reserve(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(lease.ID)
	action := func() LeaseAction {
		return LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
	}
	read := func(leaseID uuid.UUID, version int64, productID, userID uuid.UUID, at time.Time, want bool) {
		t.Helper()
		opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
			got, err := VerifyAssignment(ctx, tx, leaseID, version, productID, userID, at)
			if err == nil && got != want {
				t.Errorf("assignment at %s version %d = %t, want %t", lease.State, version, got, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		read(id, int64(lease.Version), product, user, now, want)
	}
	transition := func(next Lease, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		lease = next
	}
	check(false)
	activate := func() {
		t.Helper()
		for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
			transition(store.Apply(ctx, ApplyReceipt{
				LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side, PublicIP: lease.PublicIP,
			}, now))
			check(false)
		}
		transition(store.ConfirmExternalIP(ctx, ExternalIPProof{
			LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP,
		}))
		check(false)
		transition(store.Activate(ctx, action(), now))
		check(true)
	}
	activate()
	v := int64(lease.Version)
	read(uuid.New(), v, product, user, now, false)
	read(id, v, uuid.New(), user, now, false)
	read(id, v, product, uuid.New(), now, false)
	read(id, v-1, product, user, now, false)
	read(id, v+1, product, user, now, false)
	read(id, v, product, user, lease.ExpiresAt, false)
	read(id, v, product, user, time.Time{}, false)
	rejectAlteredProofs(t, ctx, pool, id, v, product, user, now)
	check(true)
	transition(store.Pause(ctx, action()))
	check(false)
	transition(store.Resume(ctx, action(), now))
	check(true)
	transition(store.Renew(ctx, action(), 2*time.Minute, now))
	check(true)
	read(id, v, product, user, now, false)
	// Reauthorization invalidates both old sides even for the same product.
	input.Request.Protocol = "tuic"
	transition(store.Reauthorize(ctx, action(), input.Request))
	check(false)
	activate()
	transition(store.Revoke(ctx, action()))
	check(false)
}

func rejectAlteredProofs(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, version int64, product, user uuid.UUID, now time.Time) {
	t.Helper()
	for _, tc := range []struct{ name, sql string }{
		{"owner", "UPDATE panel.exit_leases SET owner_id = 'other' WHERE id = $1"},
		{"scope", "UPDATE panel.exit_leases SET resource_scope = 'shared' WHERE id = $1"},
		{"rights", "UPDATE panel.exit_leases SET request_digest = 'unknown' WHERE id = $1"},
		{"unverified", "UPDATE panel.exit_leases SET candidate_confirmed = false WHERE id = $1"},
		{"missing_external", "UPDATE panel.exit_leases SET external_ip = NULL WHERE id = $1"},
		{"different_external", "UPDATE panel.exit_leases SET external_ip = '8.8.8.8' WHERE id = $1"},
		{"missing_entry", "DELETE FROM panel.exit_lease_receipts WHERE lease_id = $1 AND side = 'entry'"},
		{"wrong_exit_ip", "UPDATE panel.exit_lease_receipts SET public_ip = '8.8.8.8' WHERE lease_id = $1 AND side = 'exit'"},
		{"mixed_versions", "UPDATE panel.exit_lease_receipts SET version = version + 1 WHERE lease_id = $1 AND side = 'exit'"},
		{"future_pair", "UPDATE panel.exit_lease_receipts SET version = version + 1 WHERE lease_id = $1"},
		{"private_ip_on_both_sides", `WITH receipt AS (
			UPDATE panel.exit_lease_receipts SET public_ip = '10.1.2.3' WHERE lease_id = $1
		) UPDATE panel.exit_leases SET public_ip = '10.1.2.3', external_ip = '10.1.2.3' WHERE id = $1`},
		{"lost_node", "DELETE FROM panel.exit_lease_node_locks WHERE lease_id = $1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// The database now rejects a change of dedicated scope or IP.
			// Defer just that constraint until rollback so this independent
			// read-side test still encounters the altered record.
			if tc.name == "scope" || tc.name == "private_ip_on_both_sides" {
				if _, err := tx.Exec(ctx, "SET CONSTRAINTS panel.iceslab_exit_claim DEFERRED"); err != nil {
					t.Fatal(err)
				}
			}
			tag, err := tx.Exec(ctx, tc.sql, id)
			if err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("alter proof: %v, %v", tag, err)
			}
			if ok, err := VerifyAssignment(ctx, tx, id, version, product, user, now); ok || err != nil {
				t.Fatalf("altered proof accepted or unreadable: %v, %v", ok, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if ok, err := VerifyAssignment(ctx, tx, id, version, product, user, now); ok || !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("closed transaction error not propagated: %v, %v", ok, err)
			}
		})
	}
}
