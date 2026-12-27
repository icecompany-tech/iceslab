package nativegre

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGREConcurrentAdmissionPostgres(t *testing.T) {
	pool := openNativeGREPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	store := NewPostgresStore(pool)

	for index, tc := range []struct {
		name         string
		reverse      bool
		replaceNodes bool
	}{
		{name: "same_pair"},
		{name: "reversed_roles_on_shared_nodes", reverse: true},
		{name: "same_pair_with_disjoint_replacement_nodes", replaceNodes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := func(slot byte) uuid.UUID { return uuid.UUID{14: byte(index + 1), 15: slot} }
			f := newPairFixture(t)
			f.pair.Entry.NodeID, f.pair.Exit.NodeID = id(1), id(2)
			f.shared.Entry.NodeID, f.shared.Exit.NodeID = f.pair.Entry.NodeID, f.pair.Exit.NodeID
			f.resources[0].NodeID, f.resources[1].NodeID = f.pair.Entry.NodeID, f.pair.Exit.NodeID
			f.shared.LinkID, f.shared.PairID = id(3), id(4)
			f.pair.ID = f.shared.PairID
			first := f.shared
			second := first
			second.LinkID, second.AttemptID = id(5), id(6)
			a, b := NewPostgresStore(pool), NewPostgresStore(pool)
			testCoordinator := func(s *PostgresStore, pair wire.NativeGREPair, resources []wire.NativeGRELocalResources, trans *testTransport) *Coordinator {
				return New(s, trans, func(_ context.Context, p wire.NativeGREPlan) (Admission, error) {
					return trans.observe(Admission{
						Pair: pair, Resources: resources,
						Entry: wire.NativeGREAgent{NodeID: p.Entry.NodeID, Generation: p.Entry.Generation, NativeGREv1: true},
						Exit:  wire.NativeGREAgent{NodeID: p.Exit.NodeID, Generation: p.Exit.Generation, NativeGREv1: true},
					}, p, f.now)
				}, func() time.Time { return f.now })
			}
			// Same-pair contenders wait before any node lock. Different
			// pairs with reversed roles wait on the same first node lock.
			lockPrefix, lockID := "iceslab.nativegre.allocation-pair:", f.pair.ID
			if tc.reverse {
				lockPrefix, lockID = "iceslab.nativegre.allocation-node:", f.pair.Entry.NodeID
			}
			blocker, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback(ctx) }()
			if _, err := blocker.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text || $2::uuid::text,0))`, lockPrefix, lockID); err != nil {
				t.Fatal(err)
			}
			firstReserved := make(chan uuid.UUID, 2)
			allowRPC := make(chan struct{})
			defer close(allowRPC)
			probes := func(plan wire.NativeGREPlan, fence Fence) wire.NativeGREACK {
				r := wire.NativeGREACK{
					NodeID: fence.NodeID, Generation: fence.Generation, Revision: fence.Revision, PlanSHA256: fence.PlanSHA256,
					ObservedAt: f.now, OuterMTU: 1500, KernelGRE: true, PeerRoute: true, Protocol47: true, ReturnPath: true, PMTUAndMSS: true,
				}
				for _, p := range plan.Policies {
					r.Egress = append(r.Egress, wire.NativeGREEgressACK{Source: p.Source, SNAT: p.SNAT, TCP: true, UDP: true, ICMP: true})
				}
				return r
			}
			mock := func(plan wire.NativeGREPlan) *testTransport {
				return &testTransport{
					t: t, prepared: make(map[Fence]bool), active: make(map[Fence]bool), revoked: make(map[Fence]bool),
					probe: func(fence Fence) wire.NativeGREACK { return probes(plan, fence) },
				}
			}
			pair2, resources2 := f.pair, f.resources
			if tc.reverse {
				second.PairID = id(7)
				second.Entry, second.Exit = second.Exit, second.Entry
			}
			if tc.replaceNodes {
				second.Entry.NodeID, second.Exit.NodeID = id(8), id(9)
			}
			if tc.reverse || tc.replaceNodes {
				pair2 = wire.NativeGREPair{ID: second.PairID, Approved: true, Entry: second.Entry.NativeGREPairSide, Exit: second.Exit.NativeGREPairSide}
				resources2 = []wire.NativeGRELocalResources{
					{NodeID: second.Entry.NodeID}, {NodeID: second.Exit.NodeID, AssignedSNAT: f.resources[1].AssignedSNAT},
				}
			}
			ta, tb := mock(first), mock(second)
			for _, tr := range []struct {
				mock *testTransport
				p    wire.NativeGREPlan
			}{{ta, first}, {tb, second}} {
				tr.mock.hook = func(call string) error {
					if call == "prepare exit" {
						firstReserved <- tr.p.LinkID
						select {
						case <-allowRPC:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
			}
			ca, cb := testCoordinator(a, f.pair, f.resources, ta), testCoordinator(b, pair2, resources2, tb)
			type outcome struct {
				id  uuid.UUID
				err error
			}
			results := make(chan outcome, 2)
			for _, work := range []struct {
				c *Coordinator
				p wire.NativeGREPlan
			}{{ca, first}, {cb, second}} {
				go func() {
					_, err := work.c.Apply(ctx, work.p)
					results <- outcome{work.p.LinkID, err}
				}()
			}
			waitForAllocationWaiters(t, ctx, pool, lockPrefix, lockID)
			if err := blocker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var winner uuid.UUID
			select {
			case winner = <-firstReserved:
			case <-ctx.Done():
				t.Fatal("neither worker durably reserved the resources")
			}
			select {
			case loser := <-results:
				if loser.id == winner || !errors.Is(loser.err, wire.ErrNativeGREConflict) {
					t.Fatalf("conflicting worker did not lose: %+v, winner %s", loser, winner)
				}
				if tc.replaceNodes && !errors.Is(loser.err, ErrStaleRevision) {
					t.Fatalf("different endpoints were not rejected: %v", loser.err)
				}
			case <-ctx.Done():
				t.Fatal("loser was blocked by the winner's first RPC")
			}
			ids, err := store.RecoverableLinks(ctx, f.now, 10)
			if err != nil || !reflect.DeepEqual(ids, []uuid.UUID{winner}) {
				t.Fatalf("expected exactly one committed Applying row during RPC: %v (%v)", ids, err)
			}
			var winnerCoordinator, loserCoordinator *Coordinator
			var winningPlan, losingPlan wire.NativeGREPlan
			switch winner {
			case first.LinkID:
				winnerCoordinator, winningPlan = ca, first
				loserCoordinator, losingPlan = cb, second
				if len(tb.calls) != 0 {
					t.Fatalf("loser sent agent calls: %v", tb.calls)
				}
			case second.LinkID:
				winnerCoordinator, winningPlan = cb, second
				loserCoordinator, losingPlan = ca, first
				if len(ta.calls) != 0 {
					t.Fatalf("loser sent agent calls: %v", ta.calls)
				}
			default:
				t.Fatal("foreign winner")
			}
			// Send rather than close because the deferred close also frees a
			// blocked test agent if the test fails earlier.
			allowRPC <- struct{}{}
			select {
			case result := <-results:
				if result.id != winner || result.err != nil {
					t.Fatalf("winner failed: %+v", result)
				}
			case <-ctx.Done():
				t.Fatal("winner did not finish")
			}
			if tc.replaceNodes {
				if _, err := loserCoordinator.Apply(ctx, losingPlan); !errors.Is(err, ErrStaleRevision) || !errors.Is(err, wire.ErrNativeGREConflict) {
					t.Fatalf("active pair admitted different endpoints: %v", err)
				}
			}
			if err := winnerCoordinator.Revoke(ctx, winningPlan.LinkID, winningPlan.Revision); err != nil {
				t.Fatal(err)
			}
			if tc.replaceNodes {
				ta.hook, tb.hook = nil, nil
				if _, err := loserCoordinator.Apply(ctx, losingPlan); err != nil {
					t.Fatalf("new link remained blocked after the old endpoints withdrew: %v", err)
				}
				if err := loserCoordinator.Revoke(ctx, losingPlan.LinkID, losingPlan.Revision); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func waitForAllocationWaiters(t *testing.T, ctx context.Context, pool *pgxpool.Pool, prefix string, id uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	timer := time.NewTicker(5 * time.Millisecond)
	defer timer.Stop()
	for {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype='advisory' AND NOT granted
			  AND classid::bigint = (hashtextextended($1::text || $2::uuid::text,0) >> 32) & 4294967295
			  AND objid::bigint = hashtextextended($1::text || $2::uuid::text,0) & 4294967295
			  AND objsubid=1`, prefix, id).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("both workers did not wait on the expected first allocation lock")
		case <-timer.C:
		}
	}
}
