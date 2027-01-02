package exitrights

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// checkDedicatedNodeIdentity covers the node-wide exclusion independently of
// the shared catalog's IP exclusion. The same UUID is deliberately represented
// once in lower case and once in mixed case, including in the ACL supplied to
// Reserve. Each rejected second write must leave only the already committed
// winner.
func checkDedicatedNodeIdentity(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	for _, mode := range []string{"dedicated_to_shared", "shared_to_dedicated", "dedicated_to_personal", "personal_to_dedicated"} {
		lowerNode, mixedNode := dedicatedIdentityUUID(mode)
		key := "t09d-" + mode
		shared, dedicated := sharedConflictPair(key, ScopeDedicated, now)
		sharedIP, dedicatedIP, personalIP := dedicatedIdentityIPs(mode)
		shared.NodeID = lowerNode
		shared.PublicIP = sharedIP
		dedicated.Candidate.NodeID = mixedNode
		dedicated.Candidate.PublicIP = dedicatedIP
		dedicated.Request.ACL = ACL{PersonalProducts: boolSet(dedicated.Request.Product), DedicatedNodeIDs: boolSet(mixedNode)}
		personalOperationKey := ""
		if parsed, err := uuid.Parse(dedicated.Candidate.NodeID); err != nil || parsed.String() != lowerNode {
			t.Fatalf("fixture node identity is not a UUID pair: lower=%q mixed=%q err=%v", lowerNode, mixedNode, err)
		}

		switch mode {
		case "dedicated_to_shared":
			reserveDedicatedIdentityWinner(t, ctx, pool, dedicated, now)
			if err := configureConflictPool(ctx, NewStore(pool), shared); !errors.Is(err, ErrLeaseConflict) {
				t.Fatalf("mixed-case shared catalog bypassed dedicated node: %v", err)
			}
			assertDedicatedIdentityRows(t, ctx, pool, shared, dedicated, false, true)
		case "shared_to_dedicated":
			if err := configureConflictPool(ctx, NewStore(pool), shared); err != nil {
				t.Fatalf("configure shared identity fixture: %v", err)
			}
			if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, dedicated); !errors.Is(err, ErrLeaseConflict) {
				t.Fatalf("mixed-case dedicated reservation bypassed shared node: %v", err)
			}
			assertDedicatedIdentityRows(t, ctx, pool, shared, dedicated, true, false)
		case "dedicated_to_personal":
			reserveDedicatedIdentityWinner(t, ctx, pool, dedicated, now)
			personal := dedicatedIdentityPersonalRequest(key+"-personal", dedicated.Request.PoolID, lowerNode, personalIP, now)
			if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, personal); !errors.Is(err, ErrLeaseConflict) {
				t.Fatalf("mixed-case personal reservation bypassed dedicated node: %v", err)
			}
			assertDedicatedIdentityLeaseRows(t, ctx, pool, dedicated, personal, true, false)
		case "personal_to_dedicated":
			personal := dedicatedIdentityPersonalRequest(key+"-personal", dedicated.Request.PoolID, lowerNode, personalIP, now)
			personalOperationKey = personal.OperationKey
			if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, personal); err != nil {
				t.Fatalf("personal identity fixture: %v", err)
			}
			dedicated.Candidate.NodeID = mixedNode
			dedicated.Request.ACL = ACL{PersonalProducts: boolSet(dedicated.Request.Product), DedicatedNodeIDs: boolSet(mixedNode)}
			if _, err := newLeaseStoreAt(pool, now).Reserve(ctx, dedicated); !errors.Is(err, ErrLeaseConflict) {
				t.Fatalf("mixed-case dedicated reservation bypassed personal node: %v", err)
			}
			assertDedicatedIdentityLeaseRows(t, ctx, pool, dedicated, personal, false, true)
		}
		if mode == "personal_to_dedicated" {
			cleanupDedicatedIdentityRows(t, ctx, pool, shared.PoolID, dedicated.OperationKey, personalOperationKey)
		} else {
			cleanupDedicatedIdentityRows(t, ctx, pool, shared.PoolID, dedicated.OperationKey)
		}
	}
}

func dedicatedIdentityUUID(seed string) (string, string) {
	value := []byte(uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String())
	copy(value[:6], "c0ffee")
	lower := string(value)
	return lower, strings.ToUpper(lower)
}

func dedicatedIdentityIPs(mode string) (string, string, string) {
	switch mode {
	case "dedicated_to_shared":
		return "1.1.1.1", "2.2.2.2", "3.3.3.3"
	case "shared_to_dedicated":
		return "4.4.4.4", "5.5.5.5", "6.6.6.6"
	case "dedicated_to_personal":
		return "7.7.7.7", "8.8.8.8", "9.9.9.9"
	default:
		return "11.11.11.11", "12.12.12.12", "13.13.13.13"
	}
}

func reserveDedicatedIdentityWinner(t *testing.T, ctx context.Context, pool *pgxpool.Pool, request LeaseRequest, now time.Time) {
	t.Helper()
	lease, err := newLeaseStoreAt(pool, now).Reserve(ctx, request)
	if err != nil || lease.State != LeaseReserved {
		t.Fatalf("dedicated identity winner: state=%s err=%v", lease.State, err)
	}
}

func dedicatedIdentityPersonalRequest(key, poolID, nodeID, publicIP string, now time.Time) LeaseRequest {
	request := leaseTestInput(key, key+"-owner", now)
	request.Request.PoolID = poolID
	request.Request.Product = key + "-product"
	request.Request.ACL = ACL{PersonalProducts: boolSet(request.Request.Product)}
	request.Candidate = testCandidate(key+"-candidate", poolID, ScopePersonal)
	request.Candidate.NodeID = nodeID
	request.Candidate.OwnerID = request.Request.UserID
	request.Candidate.PublicIP = publicIP
	request.Request.ACL.PersonalIDs = boolSet(request.Candidate.ID)
	return request
}

func assertDedicatedIdentityRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, shared Candidate, private LeaseRequest, wantShared, wantLease bool) {
	t.Helper()
	var sharedRows, leaseRows int
	if err := pool.QueryRow(ctx, `SELECT
(SELECT count(*) FROM panel.shared_exit_candidates WHERE pool_id=$1),
(SELECT count(*) FROM panel.exit_leases WHERE operation_key=$2)`, shared.PoolID, private.OperationKey).Scan(&sharedRows, &leaseRows); err != nil {
		t.Fatal("read mixed-case identity rows: ", err)
	}
	if (sharedRows == 1) != wantShared || (leaseRows == 1) != wantLease {
		t.Fatalf("mixed-case identity left partial rows: shared=%d lease=%d wantShared=%t wantLease=%t", sharedRows, leaseRows, wantShared, wantLease)
	}
}

func assertDedicatedIdentityLeaseRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dedicated LeaseRequest, personal LeaseRequest, wantDedicated, wantPersonal bool) {
	t.Helper()
	var dedicatedRows, personalRows int
	if err := pool.QueryRow(ctx, `SELECT
(SELECT count(*) FROM panel.exit_leases WHERE operation_key=$1),
(SELECT count(*) FROM panel.exit_leases WHERE operation_key=$2)`, dedicated.OperationKey, personal.OperationKey).Scan(&dedicatedRows, &personalRows); err != nil {
		t.Fatal("read mixed-case lease rows: ", err)
	}
	if (dedicatedRows == 1) != wantDedicated || (personalRows == 1) != wantPersonal {
		t.Fatalf("mixed-case identity left partial lease rows: dedicated=%d personal=%d wantDedicated=%t wantPersonal=%t", dedicatedRows, personalRows, wantDedicated, wantPersonal)
	}
}

func cleanupDedicatedIdentityRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, poolID string, operationKeys ...string) {
	t.Helper()
	for _, operationKey := range operationKeys {
		if operationKey == "" {
			continue
		}
		if _, err := pool.Exec(ctx, "DELETE FROM panel.exit_leases WHERE operation_key=$1", operationKey); err != nil {
			t.Fatal("cleanup mixed-case identity lease: ", err)
		}
	}
	if _, err := pool.Exec(ctx, "DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", poolID); err != nil {
		t.Fatal("cleanup mixed-case identity pool: ", err)
	}
}
