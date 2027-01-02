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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

// TestDedicatedSharedNodeRacePersistencePostgres covers the missing T09
// persistence assertions around the existing raceSharedExit helper. The
// helper proves that exactly one side wins; this test proves that the winner
// still protects the node and public IP after a Store restart, while an
// unrelated node remains usable.
func TestDedicatedSharedNodeRacePersistencePostgres(t *testing.T) {
	const database = "iceslab_dedicated_shared_race_test"
	dsn := os.Getenv("ICESLAB_DEDICATED_SHARED_RACE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_DEDICATED_SHARED_RACE_TEST_DATABASE_URL")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() != "127.0.0.1" ||
		parsed.Path != "/"+database || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		t.Fatal("expected a dedicated loopback database URL without options")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("expected an explicit loopback TCP port")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database || int(cfg.ConnConfig.Port) != port {
		t.Fatal("invalid dedicated/shared race connection configuration")
	}
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	observer, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal("cannot open dedicated/shared race database")
	}
	defer observer.Close()
	var fresh bool
	if err := observer.QueryRow(ctx, `SELECT current_database() = $1
 AND inet_server_addr() = '127.0.0.1'::inet AND inet_server_port() = $2
 AND to_regclass('public.users') IS NULL
 AND to_regnamespace('panel') IS NULL
 AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, database, port).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing to bootstrap anything except the fresh dedicated loopback database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	for _, catalogFirst := range []bool{true, false} {
		key := "dedicated-shared-race-"
		if catalogFirst {
			key += "catalog-first"
		} else {
			key += "dedicated-first"
		}
		runDedicatedSharedNodeRacePersistence(t, ctx, observer, cfg, key, now, catalogFirst)
	}
	checkLegacyDedicatedEnds(t, ctx, observer, now)
	for _, mode := range []string{"attach", "enable", "native"} {
		checkDedicatedTransitRace(t, observer, now, false, mode)
		checkDedicatedTransitRace(t, observer, now, true, mode)
	}
	checkDedicatedCascade(t, ctx, observer, now)
	checkDedicatedNodeIdentity(t, ctx, observer, now)
}

func runDedicatedSharedNodeRacePersistence(t *testing.T, ctx context.Context, observer *pgxpool.Pool, cfg *pgxpool.Config, key string, now time.Time, catalogFirst bool) {
	t.Helper()
	shared, dedicated := sharedConflictPair(key, ScopeDedicated, now)
	// Reuse the lock-wait race with two spellings of the very same VPS.
	shared.NodeID, dedicated.Candidate.NodeID = dedicatedIdentityUUID(key)
	dedicated.Request.ACL.DedicatedNodeIDs = boolSet(dedicated.Candidate.NodeID)
	raceSharedExit(t, observer, shared, dedicated, catalogFirst)

	var catalog, lease bool
	if err := observer.QueryRow(ctx, `SELECT
 EXISTS (SELECT FROM panel.shared_exit_candidates WHERE pool_id=$1 AND candidate_id=$2),
 EXISTS (SELECT FROM panel.exit_leases WHERE operation_key=$3 AND state='reserved')`,
		shared.PoolID, shared.ID, dedicated.OperationKey).Scan(&catalog, &lease); err != nil {
		t.Fatal("read dedicated/shared race outcome")
	}
	if catalog == lease {
		t.Fatalf("race must leave exactly one durable winner: catalog=%t lease=%t", catalog, lease)
	}
	verifyConflictWinner(t, observer, shared, dedicated, catalog)

	restarted, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal("cannot open restarted dedicated/shared race connection")
	}
	defer restarted.Close()
	store := NewStore(restarted)
	store.now = func() time.Time { return now }

	// A fresh Store must retain the node-wide exclusion: a second dedicated
	// operation on the same VPS and a different public IP remains refused.
	next := leaseTestInput(key+"-next", dedicated.Request.UserID, now)
	next.Candidate = testCandidate(key+"-next", dedicated.Request.PoolID, ScopeDedicated)
	next.Candidate.OwnerID = dedicated.Request.UserID
	next.Candidate.NodeID = dedicated.Candidate.NodeID
	next.Request.ACL = ACL{PersonalProducts: boolSet(dedicated.Request.Product), DedicatedNodeIDs: boolSet(next.Candidate.NodeID)}
	if _, err := store.Reserve(ctx, next); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("new dedicated IP bypassed the existing node exclusion: %v", err)
	}

	// An unrelated node and user remain sellable on a distinct public IP.
	neighbor := leaseTestInput(key+"-neighbor", key+"-neighbor-user", now)
	neighbor.Candidate = testCandidate(key+"-neighbor", neighbor.Request.PoolID, ScopePersonal)
	neighbor.Candidate.OwnerID = neighbor.Request.UserID
	neighbor.Candidate.NodeID = key + "-neighbor-node"
	// testCandidate derives an independent IP for each race direction.
	// Reusing the first neighbor's IP would test a real global conflict.
	neighbor.Request.ACL = ACL{PersonalProducts: boolSet(neighbor.Request.Product), PersonalIDs: boolSet(neighbor.Candidate.ID)}
	if _, err := store.Reserve(ctx, neighbor); err != nil {
		t.Fatalf("unrelated node/user was affected by the race winner: %v", err)
	}

	// Reusing the winner's public IP from another node must not bypass the
	// global live-IP lock, regardless of which side won the race.
	heldIP := dedicated.Candidate.PublicIP
	if catalog {
		heldIP = shared.PublicIP
	}
	foreign := leaseTestInput(key+"-foreign-ip", key+"-foreign-user", now)
	foreign.Candidate = testCandidate(key+"-foreign-ip", foreign.Request.PoolID, ScopePersonal)
	foreign.Candidate.OwnerID = foreign.Request.UserID
	foreign.Candidate.NodeID = key + "-foreign-node"
	foreign.Candidate.PublicIP = heldIP
	foreign.Request.ACL = ACL{PersonalProducts: boolSet(foreign.Request.Product), PersonalIDs: boolSet(foreign.Candidate.ID)}
	if _, err := store.Reserve(ctx, foreign); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("same public IP was reusable from another node: %v", err)
	}
}
