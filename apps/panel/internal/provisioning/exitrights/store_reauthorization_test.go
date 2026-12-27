package exitrights

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The caller owns a fresh migrated database. No test below relies on another
// case's rows or on a Store retaining in-memory state across calls.
func testLeaseReauthorizationPostgres(t *testing.T, pool *pgxpool.Pool) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for i, state := range []LeaseState{LeaseApplying, LeaseActive, LeasePaused} {
		for j, change := range []string{"acl", "protocol", "both"} {
			t.Run("reauthorize/"+string(state)+"/"+change, func(t *testing.T) {
				ctx := t.Context()
				key := fmt.Sprintf("pg-reauth-%d-%d", i, j)
				original := leaseTestInput(key, key+"-owner", now)
				original.Candidate.ID = key + "-candidate"
				original.Candidate.NodeID = key + "-node"
				original.Candidate.PublicIP = fmt.Sprintf("11.43.%d.%d", i+1, j+1)
				original.Request.ACL.PersonalIDs = boolSet(original.Candidate.ID)
				updated := original
				if change != "protocol" {
					// Change the ACL fingerprint alone without denying this resource.
					updated.Request.ACL.PersonalIDs = boolSet(original.Candidate.ID, key+"-second")
				}
				if change != "acl" {
					updated.Request.Protocol = "tuic"
				}
				l, err := newLeaseStoreAt(pool, now).Reserve(ctx, original)
				if err != nil || l.State != LeaseReserved {
					t.Fatalf("reserve: %v", err)
				}
				action := func(version uint64) LeaseAction {
					return LeaseAction{LeaseID: l.ID, OperationKey: key, Version: version}
				}
				proof := func(version uint64) ExternalIPProof {
					return ExternalIPProof{LeaseID: l.ID, OperationKey: key, Version: version, PublicIP: l.PublicIP}
				}
				receipt := func(version uint64, side LeaseSide) ApplyReceipt {
					return ApplyReceipt{LeaseID: l.ID, OperationKey: key, Version: version, PublicIP: l.PublicIP, Side: side}
				}
				sides := []LeaseSide{LeaseSideEntry, LeaseSideExit}
				refusePublication := func(version uint64) {
					t.Helper()
					if _, err := NewStore(pool).Resume(ctx, action(version), now); !errors.Is(err, ErrLeaseState) {
						t.Fatalf("resume without fresh evidence: %v", err)
					}
					if _, err := NewStore(pool).Activate(ctx, action(version), now); !errors.Is(err, ErrLeaseState) {
						t.Fatalf("activate without fresh evidence: %v", err)
					}
				}
				collect := func(version uint64) {
					t.Helper()
					for i, side := range sides {
						applied, err := NewStore(pool).Apply(ctx, receipt(version, side), now)
						if err != nil || applied.State != LeaseApplying || len(applied.Applied) != i+1 || applied.ExternalIP != "" {
							t.Fatalf("apply %s on version %d: %v", side, version, err)
						}
						refusePublication(version)
						if i == 0 {
							if _, err := NewStore(pool).ConfirmExternalIP(ctx, proof(version)); !errors.Is(err, ErrLeaseState) {
								t.Fatalf("proof with only one side: %v", err)
							}
						}
					}
					confirmed, err := NewStore(pool).ConfirmExternalIP(ctx, proof(version))
					if err != nil || confirmed.ExternalIP != l.PublicIP || len(confirmed.Applied) != 2 {
						t.Fatalf("confirm version %d: %v", version, err)
					}
				}
				collect(l.Version)
				if state != LeaseApplying {
					if _, err := NewStore(pool).Activate(ctx, action(l.Version), now); err != nil {
						t.Fatal(err)
					}
				}
				if state == LeasePaused {
					if _, err := NewStore(pool).Pause(ctx, action(l.Version+1)); err != nil {
						t.Fatal(err)
					}
				}
				before, err := newLeaseStoreAt(pool, now).Reserve(ctx, original)
				if err != nil || before.ID != l.ID || before.State != state || before.ExternalIP != l.PublicIP || len(before.Applied) != 2 {
					t.Fatalf("initial replay for %s: %v", state, err)
				}
				next, err := NewStore(pool).Reauthorize(ctx, action(before.Version), updated.Request)
				version := before.Version + 1
				if err != nil || next.ID != l.ID || next.Version != version || next.State != LeaseReserved || next.ExternalIP != "" || len(next.Applied) != 0 {
					t.Fatalf("reauthorize: state=%s version=%d err=%v", next.State, next.Version, err)
				}
				checkReset := func() {
					t.Helper()
					// Check committed rows before replay can mask a missing row.
					var clean bool
					err := pool.QueryRow(ctx, `SELECT state='reserved' AND version=$2 AND external_ip IS NULL
                        AND NOT EXISTS (SELECT FROM panel.exit_lease_receipts WHERE lease_id=$1)
                        FROM panel.exit_leases WHERE id=$1`, l.ID, version).Scan(&clean)
					if err != nil || !clean {
						t.Fatalf("committed reset: %v", err)
					}
					if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, original); !errors.Is(err, ErrLeaseConflict) {
						t.Fatalf("old request replay: %v", err)
					}
					replay, err := newLeaseStoreAt(pool, now).Reserve(ctx, updated)
					if err != nil || replay.ID != l.ID || replay.Version != version || replay.State != LeaseReserved || replay.Protocol != updated.Request.Protocol || replay.ExternalIP != "" || len(replay.Applied) != 0 || !replay.ExpiresAt.Equal(l.ExpiresAt) {
						t.Fatalf("new request replay: %v", err)
					}
				}
				checkReset()
				refusePublication(version)
				for _, side := range sides {
					if _, err := NewStore(pool).Apply(ctx, before.Applied[side], now); !errors.Is(err, ErrLeaseStale) {
						t.Fatalf("replayed %s receipt: %v", side, err)
					}
					if _, err := NewStore(pool).Apply(ctx, receipt(before.Version, side), now); !errors.Is(err, ErrLeaseStale) {
						t.Fatalf("prior revision %s receipt: %v", side, err)
					}
				}
				if _, err := NewStore(pool).ConfirmExternalIP(ctx, proof(l.Version)); !errors.Is(err, ErrLeaseStale) {
					t.Fatalf("replayed external proof: %v", err)
				}
				checkReset()
				collect(version)
				active, err := NewStore(pool).Activate(ctx, action(version), now)
				if err != nil || active.State != LeaseActive || active.Version != version+1 {
					t.Fatalf("reactivation: %v", err)
				}
				replay, err := newLeaseStoreAt(pool, now).Reserve(ctx, updated)
				if err != nil || replay.State != LeaseActive || replay.ID != l.ID || replay.Version != active.Version || replay.ExternalIP != l.PublicIP || len(replay.Applied) != 2 {
					t.Fatalf("active replay: %v", err)
				}
				for _, side := range sides {
					if replay.Applied[side] != receipt(version, side) {
						t.Fatalf("missing fresh %s receipt", side)
					}
				}
				if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, original); !errors.Is(err, ErrLeaseConflict) {
					t.Fatalf("old request replay after reactivation: %v", err)
				}
			})
		}
	}
}
