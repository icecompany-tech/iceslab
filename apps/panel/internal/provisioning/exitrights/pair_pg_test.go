package exitrights

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestPairedExitLeasePostgres(t *testing.T) {
	const database = "iceslab_paired_lease_test"
	dsn := os.Getenv("ICESLAB_PAIRED_LEASE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_PAIRED_LEASE_TEST_DATABASE_URL for iceslab_paired_lease_test")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed == nil {
		t.Fatal("ICESLAB_PAIRED_LEASE_TEST_DATABASE_URL must be a valid URL")
	}
	port, portErr := strconv.Atoi(parsed.Port())
	if portErr != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") ||
		parsed.Hostname() != "127.0.0.1" || port < 1 || port > 65535 || parsed.Path != "/"+database ||
		parsed.RawQuery != "sslmode=disable" || parsed.Fragment != "" || parsed.ForceQuery {
		t.Fatal("ICESLAB_PAIRED_LEASE_TEST_DATABASE_URL must be a loopback URL with a valid TCP port, sslmode=disable, and the named fresh database")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database || int(cfg.ConnConfig.Port) != port {
		t.Fatal("invalid paired lease connection configuration")
	}
	cfg.MaxConns = 8
	guardPool, err := pgxpool.NewWithConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	var fresh bool
	err = guardPool.QueryRow(ctx, `SELECT current_database() = $1
		AND inet_server_addr() = '127.0.0.1'::inet
		AND inet_server_port() = $2
		AND to_regnamespace('panel') IS NULL
		AND to_regclass('public.users') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`, database, port).Scan(&fresh)
	guardPool.Close()
	if err != nil || !fresh {
		t.Fatal("refusing to bootstrap a nonempty or unexpected paired lease database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("fresh database guard: exit_leases has %d rows", count)
	}

	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	t.Run("pair_is_atomic_and_protocol_scoped", func(t *testing.T) {
		testPairedLeaseLifecycle(t, ctx, pool, now)
	})
	t.Run("ttl_starts_after_node_lock", func(t *testing.T) {
		testPairLockWait(t, ctx, pool, now)
	})
	t.Run("pair_vs_pair_competition", func(t *testing.T) {
		testPairedLeaseCompetition(t, ctx, pool, now)
	})
	t.Run("replay_vs_occupied_ip", func(t *testing.T) {
		testPairReplayLockOrder(t, ctx, pool, now)
	})
	t.Run("pair_vs_solo_competition", func(t *testing.T) {
		testPairedSoloCompetition(t, ctx, pool, now)
	})
}

func testPairedLeaseLifecycle(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	owner := uuid.New()
	candidate := pairedCandidate(uuid.New(), uuid.New(), "8.8.8.8", owner)
	xrayProduct, awgProduct := uuid.New(), uuid.New()
	xray, awg := pairedLeaseRequests(candidate, owner, xrayProduct, awgProduct, now)
	xray.Quarantine = time.Minute
	awg.Quarantine = 2 * time.Minute
	store := newLeaseStoreAt(pool, now)

	// A rejected half must not publish or reserve the other half. Use the
	// same operation IDs afterwards to prove that neither was consumed.
	for name, mutate := range map[string]func(*LeaseRequest, *LeaseRequest){
		"missing xray grant":              func(x, a *LeaseRequest) { x.Request.ACL = ACL{} },
		"denied awg grant":                func(x, a *LeaseRequest) { a.Request.ACL.DeniedProducts = boolSet(a.Request.Product) },
		"foreign owner":                   func(x, a *LeaseRequest) { a.Candidate.OwnerID = uuid.NewString() },
		"different product authorization": func(x, a *LeaseRequest) { a.Request.Product = uuid.NewString() },
		"different protocol order": func(x, a *LeaseRequest) {
			x.Request.Protocol, a.Request.Protocol = a.Request.Protocol, x.Request.Protocol
		},
		"same operation":     func(x, a *LeaseRequest) { a.OperationKey = x.OperationKey },
		"ambiguous catalog":  func(x, a *LeaseRequest) { a.Candidates = []Candidate{a.Candidate} },
		"unconfirmed awg":    func(x, a *LeaseRequest) { a.Candidate.Confirmed = false },
		"duplicate capacity": func(x, a *LeaseRequest) { x.Candidate.Capacity = 2 },
		"different exits":    func(x, a *LeaseRequest) { a.Candidate.PublicIP = "1.1.1.1" },
	} {
		x, a := xray, awg
		mutate(&x, &a)
		if _, _, err := store.ReservePair(ctx, x, a); err == nil {
			t.Fatalf("accepted invalid pair: %s", name)
		}
	}
	var partial bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM panel.exit_leases)").Scan(&partial); err != nil || partial {
		t.Fatal("a failed reservation left a partial pair")
	}
	firstXray, firstAWG, err := store.ReservePair(ctx, xray, awg)
	if err != nil {
		t.Fatal(err)
	}
	assertPairedLeases(t, firstXray, firstAWG, candidate, owner, xrayProduct, awgProduct)
	reversedXray, reversedAWG := xray, awg
	reversedXray.OperationKey, reversedAWG.OperationKey = awg.OperationKey, xray.OperationKey
	if _, _, err := store.ReservePair(ctx, reversedXray, reversedAWG); err == nil {
		t.Fatal("inverted operation keys were accepted")
	}
	if firstXray.ID == firstAWG.ID || firstXray.OperationKey == firstAWG.OperationKey {
		t.Fatal("paired leases must have distinct durable IDs and operation keys")
	}

	replayXray, replayAWG, err := store.ReservePair(ctx, xray, awg)
	if err != nil || replayXray.ID != firstXray.ID || replayAWG.ID != firstAWG.ID ||
		replayXray.Version != firstXray.Version || replayAWG.Version != firstAWG.Version {
		t.Fatalf("pair replay states=%s/%s versions=%d/%d err=%v", replayXray.State, replayAWG.State, replayXray.Version, replayAWG.Version, err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases").Scan(&count); err != nil {
		t.Fatal(err)
	} else if count != 2 {
		t.Fatalf("idempotent pair inserted %d rows", count)
	}

	if _, err := store.Reserve(ctx, xray); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("ordinary Reserve of paired xray arm: %v", err)
	}
	if _, err := store.Reserve(ctx, awg); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("ordinary Reserve of paired AWG arm: %v", err)
	}

	changedProtocol := xray.Request
	changedProtocol.Protocol = "amneziawg"
	if _, err := store.Reauthorize(ctx, LeaseAction{LeaseID: firstXray.ID, OperationKey: firstXray.OperationKey, Version: firstXray.Version}, changedProtocol); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("protocol-changing Reauthorize was accepted: %v", err)
	}
	var protocol string
	if err := pool.QueryRow(ctx, "SELECT protocol FROM panel.exit_leases WHERE id=$1", firstXray.ID).Scan(&protocol); err != nil {
		t.Fatal(err)
	}
	if protocol != "xray" {
		t.Fatalf("failed protocol reauthorization mutated arm to %q", protocol)
	}

	firstXray = activatePairedLease(t, ctx, store, firstXray, now)
	firstAWG = activatePairedLease(t, ctx, store, firstAWG, now)
	assertAssignment(t, ctx, pool, firstXray, xrayProduct, owner, true)
	assertAssignment(t, ctx, pool, firstAWG, awgProduct, owner, true)
	assertAssignment(t, ctx, pool, firstXray, awgProduct, owner, false)
	assertAssignment(t, ctx, pool, firstAWG, xrayProduct, owner, false)

	firstXray, err = store.Revoke(ctx, leaseAction(firstXray))
	if err != nil || firstXray.State != LeaseWithdrawing {
		t.Fatalf("revoke xray arm state=%s err=%v", firstXray.State, err)
	}
	if _, err := store.Reserve(ctx, pairedFreshRequest(candidate, owner, uuid.New(), "xray", now)); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("xray withdrawal released shared IP early: %v", err)
	}
	firstXray = cleanupAndReleasePairedLease(t, ctx, store, firstXray, now.Add(time.Minute))
	if firstXray.State != LeaseReleased {
		t.Fatalf("released xray arm state=%s", firstXray.State)
	}
	if _, err := store.Reserve(ctx, pairedFreshRequest(candidate, owner, uuid.New(), "xray", now)); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("AWG arm did not retain the shared IP after xray release: %v", err)
	}

	assertAssignment(t, ctx, pool, firstAWG, awgProduct, owner, true)
	firstAWG, err = store.Revoke(ctx, leaseAction(firstAWG))
	if err != nil || firstAWG.State != LeaseWithdrawing {
		t.Fatalf("revoke AWG arm state=%s err=%v", firstAWG.State, err)
	}
	firstAWG = cleanupAndReleasePairedLease(t, ctx, store, firstAWG, now.Add(2*time.Minute))
	if firstAWG.State != LeaseReleased {
		t.Fatalf("released AWG arm state=%s", firstAWG.State)
	}
	fresh, err := store.Reserve(ctx, pairedFreshRequest(candidate, owner, uuid.New(), "xray", now.Add(3*time.Minute)))
	if err != nil || fresh.State != LeaseReserved || fresh.ID == firstXray.ID || fresh.ID == firstAWG.ID {
		t.Fatalf("fresh sale after both arms released state=%s err=%v", fresh.State, err)
	}
}

func testPairedLeaseCompetition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	candidate := pairedCandidate(uuid.New(), uuid.New(), "1.1.1.1", uuid.New())
	inputs := make([][2]LeaseRequest, 2)
	for i := range inputs {
		owner := uuid.New()
		inputs[i][0], inputs[i][1] = pairedLeaseRequests(candidate, owner, uuid.New(), uuid.New(), now)
	}
	results := make(chan error, len(inputs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range inputs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, err := NewStore(pool).ReservePair(ctx, inputs[i][0], inputs[i][1])
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	var successes, conflicts int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrLeaseConflict):
			conflicts++
		default:
			t.Fatalf("unexpected competing pair error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("competing pair results: successes=%d conflicts=%d", successes, conflicts)
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases WHERE public_ip=$1::inet", candidate.PublicIP).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("losing pair left partial rows: %d", rows)
	}
}

func testPairedSoloCompetition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	candidate := pairedCandidate(uuid.New(), uuid.New(), "9.9.9.9", uuid.New())
	owner := uuid.New()
	pairXray, pairAWG := pairedLeaseRequests(candidate, owner, uuid.New(), uuid.New(), now)
	solo := pairedFreshRequest(candidate, uuid.New(), uuid.New(), "xray", now)
	results := make(chan error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, _, err := NewStore(pool).ReservePair(ctx, pairXray, pairAWG)
		results <- err
	}()
	go func() {
		defer wg.Done()
		<-start
		_, err := NewStore(pool).Reserve(ctx, solo)
		results <- err
	}()
	close(start)
	wg.Wait()
	close(results)
	var pairOK, soloOK, conflicts int
	for err := range results {
		if err == nil {
			// The solo call is the only operation with one row, so identify the
			// winner from the database below instead of relying on goroutine order.
			continue
		}
		if errors.Is(err, ErrLeaseConflict) {
			conflicts++
			continue
		}
		t.Fatalf("unexpected pair/solo error: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM panel.exit_leases WHERE public_ip=$1::inet", candidate.PublicIP).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	switch rows {
	case 1:
		soloOK = 1
	case 2:
		pairOK = 1
	default:
		t.Fatalf("pair/solo left %d rows", rows)
	}
	if conflicts != 1 || pairOK+soloOK != 1 {
		t.Fatalf("pair/solo results: pair=%d solo=%d conflicts=%d rows=%d", pairOK, soloOK, conflicts, rows)
	}
}

func pairedLeaseRequests(candidate Candidate, owner, xrayProduct, awgProduct uuid.UUID, now time.Time) (LeaseRequest, LeaseRequest) {
	xray := pairedFreshRequest(candidate, owner, xrayProduct, "xray", now)
	awg := pairedFreshRequest(candidate, owner, awgProduct, "amneziawg", now)
	return xray, awg
}

func pairedFreshRequest(candidate Candidate, owner, product uuid.UUID, protocol string, now time.Time) LeaseRequest {
	candidate.OwnerID = owner.String()
	return LeaseRequest{
		OperationKey: "paired-" + uuid.NewString(),
		Request: Request{
			UserID: owner.String(), PoolID: candidate.PoolID, Product: product.String(), Protocol: protocol,
			ACL: ACL{PersonalProducts: boolSet(product.String()), PersonalIDs: boolSet(candidate.ID)},
		},
		Candidate: candidate, TTL: 5 * time.Minute, Quarantine: time.Minute, Now: now,
	}
}

func pairedCandidate(id, node uuid.UUID, publicIP string, owner uuid.UUID) Candidate {
	return Candidate{
		ID: id.String(), PoolID: "paired-pool-" + node.String(), NodeID: node.String(), PublicIP: publicIP,
		Scope: ScopePersonal, OwnerID: owner.String(), Weight: 1, Capacity: 1,
		Healthy: true, Confirmed: true, State: AddressConfirmed,
	}
}

func assertPairedLeases(t *testing.T, xray, awg Lease, candidate Candidate, owner, xrayProduct, awgProduct uuid.UUID) {
	t.Helper()
	if xray.State != LeaseReserved || awg.State != LeaseReserved || xray.Protocol != "xray" || awg.Protocol != "amneziawg" ||
		xray.UserID != owner.String() || awg.UserID != owner.String() || xray.CandidateID != candidate.ID || awg.CandidateID != candidate.ID ||
		xray.PublicIP != candidate.PublicIP || awg.PublicIP != candidate.PublicIP || xray.Product != xrayProduct.String() || awg.Product != awgProduct.String() {
		t.Fatalf("invalid paired lease states: xray=%s awg=%s protocols=%s/%s", xray.State, awg.State, xray.Protocol, awg.Protocol)
	}
}

func activatePairedLease(t *testing.T, ctx context.Context, store *Store, lease Lease, now time.Time) Lease {
	t.Helper()
	var err error
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		lease, err = store.Apply(ctx, ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Side: side, PublicIP: lease.PublicIP}, now)
		if err != nil {
			t.Fatalf("apply %s: %v", side, err)
		}
	}
	lease, err = store.ConfirmExternalIP(ctx, ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatalf("confirm external IP: %v", err)
	}
	lease, err = store.Activate(ctx, LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	return lease
}

func assertAssignment(t *testing.T, ctx context.Context, pool *pgxpool.Pool, lease Lease, product, user uuid.UUID, want bool) {
	t.Helper()
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		got, err := VerifyAssignment(ctx, tx, uuid.MustParse(lease.ID), int64(lease.Version), product, user, time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC))
		if err == nil && got != want {
			t.Errorf("VerifyAssignment(%s)=%t, want %t", lease.Protocol, got, want)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func leaseAction(lease Lease) LeaseAction {
	return LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}
}

func cleanupAndReleasePairedLease(t *testing.T, ctx context.Context, store *Store, lease Lease, at time.Time) Lease {
	t.Helper()
	store.now = func() time.Time { return at }
	var err error
	for _, side := range []LeaseSide{LeaseSideEntry, LeaseSideExit} {
		lease, err = store.Cleanup(ctx, CleanupReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP, Side: side, SessionsClosed: true, ForwardsClosed: true})
		if err != nil {
			t.Fatalf("cleanup %s: %v", side, err)
		}
	}
	if _, err := store.Release(ctx, LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Now: lease.QuarantineUntil}); !errors.Is(err, ErrLeaseState) {
		t.Fatal("future time bypassed quarantine")
	}
	releaseAt := lease.QuarantineUntil
	store.now = func() time.Time { return releaseAt }
	lease, err = store.Release(ctx, LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, Now: lease.QuarantineUntil})
	if err != nil {
		t.Fatalf("release: %v", err)
	}
	return lease
}

// Advance a controlled clock only once PostgreSQL confirms the reservation
// is waiting for the same node advisory lock as the single-lease writer.
func testPairLockWait(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	owner := uuid.New()
	c := pairedCandidate(uuid.New(), uuid.New(), "8.8.4.4", owner)
	a, b := pairedLeaseRequests(c, owner, uuid.New(), uuid.New(), now)
	a.TTL, b.TTL = time.Second, 2*time.Second
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(t.Context()) }()
	if _, err := gate.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('iceslab.exit_lease.node.' || $1, 0))", c.NodeID); err != nil {
		t.Fatal(err)
	}
	var elapsed atomic.Bool
	store := NewStore(pool)
	store.now = func() time.Time {
		if elapsed.Load() {
			return now.Add(10 * time.Second)
		}
		return now
	}
	type result struct {
		a, b Lease
		err  error
	}
	done := make(chan result, 1)
	go func() {
		first, second, err := store.ReservePair(ctx, a, b)
		done <- result{first, second, err}
	}()
	for {
		var waiting bool
		if err := gate.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("node lock wait missing")
		case <-done:
			t.Fatal("reservation bypassed node lock")
		case <-time.After(10 * time.Millisecond):
		}
	}
	elapsed.Store(true)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || !got.a.ExpiresAt.Equal(now.Add(11*time.Second)) || !got.b.ExpiresAt.Equal(now.Add(12*time.Second)) {
		t.Fatalf("paired TTL included lock wait: %v", got.err)
	}
	if _, err := pool.Exec(ctx, "UPDATE panel.exit_leases SET operation_key=$1 WHERE id=$2", uuid.NewString(), got.a.ID); err == nil {
		t.Fatal("paired operation key changed")
	}
}

// Hold the smaller operation key and wait for a competing single sale to
// reach it. The larger key must remain lockable, even if storage order differs.
func testPairReplayLockOrder(t *testing.T, ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	owner := uuid.New()
	c := pairedCandidate(uuid.New(), uuid.New(), "1.0.0.1", owner)
	x, a := pairedLeaseRequests(c, owner, uuid.New(), uuid.New(), now)
	x.OperationKey, a.OperationKey = "a-second", "Z-first"
	store := newLeaseStoreAt(pool, now)
	first, second, err := store.ReservePair(ctx, x, a)
	if err != nil {
		t.Fatal(err)
	}
	// Move the first key behind the second in a sequential scan.
	if _, err := pool.Exec(ctx, "UPDATE panel.exit_leases SET state=state WHERE id=$1", second.ID); err != nil {
		t.Fatal(err)
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(t.Context()) }()
	if _, err := gate.Exec(ctx, "SELECT id FROM panel.exit_leases WHERE id=$1 FOR UPDATE", second.ID); err != nil {
		t.Fatal(err)
	}
	waitBlocked := func(want int) {
		t.Helper()
		for {
			var count int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND cardinality(pg_blocking_pids(pid))>0").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count >= want {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("expected competing row locks")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	sale := make(chan error, 1)
	go func() {
		_, err := store.Reserve(ctx, pairedFreshRequest(c, uuid.New(), uuid.New(), "xray", now))
		sale <- err
	}()
	waitBlocked(1)
	if _, err := gate.Exec(ctx, "SELECT id FROM panel.exit_leases WHERE id=$1 FOR UPDATE NOWAIT", first.ID); err != nil {
		t.Fatal("occupied IP locked larger operation key first")
	}
	replay := make(chan bool, 1)
	go func() {
		gotX, gotA, err := store.ReservePair(ctx, x, a)
		replay <- err == nil && gotX.ID == first.ID && gotA.ID == second.ID
	}()
	waitBlocked(2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-sale; !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("competing sale: %v", err)
	}
	if !<-replay {
		t.Fatal("existing pair did not replay")
	}
}
