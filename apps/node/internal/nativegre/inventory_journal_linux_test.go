package nativegre

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLinuxInventoryJournalOwner(t *testing.T) {
	t.Run("prepared", func(t *testing.T) {
		f := newInventoryJournalFixture(t, Prepared)
		f.check(t, f.drawing, Prepared, nil)

		wrongOwner := f.drawing
		wrongOwner.Fence.Owner.AttemptID = testID(80)
		wrongOwner.Netlink.Owner = wrongOwner.Fence.Owner
		authorityCalls := len(f.kernel.authority)
		f.check(t, wrongOwner, Prepared, ErrNativeGREConflict)
		f.check(t, f.drawing, Active, ErrNativeGREConflict)
		wrongDeadline := f.drawing
		wrongDeadline.Fence.ValidUntil = wrongDeadline.Fence.ValidUntil.Add(-time.Second)
		f.check(t, wrongDeadline, Prepared, ErrNativeGREConflict)
		*f.now = f.record.ValidUntil
		f.check(t, f.drawing, Prepared, ErrNativeGREUnready)
		if len(f.kernel.authority) != authorityCalls {
			t.Fatal("physical proof started after the journal rejected the drawing")
		}
		if got := loadTestRecord(t, f.runtime.journal, f.record.Owner.Slot); got != f.record {
			t.Fatal("checking inventory changed the journal")
		}
	})

	t.Run("active", func(t *testing.T) {
		f := newInventoryJournalFixture(t, Active)
		f.check(t, f.drawing, Active, nil)
		claim := f.routes.owned[f.record.Owner.Slot]
		var forward rpdbObject
		for _, row := range claim.projection {
			if !row.rule && row.route.Kind == TunnelRoute {
				forward = row
				break
			}
		}
		if _, confirmed := claim.acked[forward]; !confirmed {
			t.Fatal("fixture did not confirm the forwarding route")
		}

		delete(claim.acked, forward)
		f.check(t, f.drawing, Active, ErrNativeGREConflict)
		claim.acked[forward] = struct{}{}
		delete(f.kernel.objects, forward)
		f.check(t, f.drawing, Active, ErrNativeGREConflict)
		f.kernel.objects[forward] = struct{}{}
		f.check(t, f.drawing, Active, nil)
		if got := loadTestRecord(t, f.runtime.journal, f.record.Owner.Slot); got != f.record {
			t.Fatal("route proof changed the journal")
		}
	})

	t.Run("closing during authority", func(t *testing.T) {
		f := newInventoryJournalFixture(t, Active)
		closing := f.record
		closing.Phase, closing.ProbeSHA = Closing, [32]byte{}
		original := f.routes.authority
		var transitionErr error
		var called bool
		f.routes.authority = func(ctx context.Context, local Endpoint, id JournalIdentity, plan NetlinkPlan, index int, action RPDBAction) (func(), error) {
			if action != RPDBCheck || called {
				t.Fatal("unexpected RPDB authority call")
			}
			called = true
			// A bounded lock makes re-entering the journal gate a test failure
			// instead of hanging the suite if the first read forgot to release it.
			ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			transitionErr = storeInventoryJournalRecord(ctx, f.runtime.journal, closing)
			if transitionErr != nil {
				return nil, transitionErr
			}
			return original(ctx, local, id, plan, index, action)
		}
		f.check(t, f.drawing, Active, ErrNativeGREConflict)
		if !called || transitionErr != nil {
			t.Fatalf("Closing must commit during RPDB authority: called=%t, err=%v", called, transitionErr)
		}
		if got := loadTestRecord(t, f.runtime.journal, f.record.Owner.Slot); got != closing {
			t.Fatal("the committed Closing record was lost")
		}
	})
}

type inventoryJournalFixture struct {
	runtime *RecoveredExecutor
	routes  *LinuxRPDB
	kernel  *rpdbFake
	nft     *nftFake
	drawing Drawing
	now     *time.Time
	record  Record
}

func newInventoryJournalFixture(t *testing.T, phase Phase) inventoryJournalFixture {
	t.Helper()
	ctx := t.Context()
	routes, kernel, plan := rpdbFixture(t, ExitSide)
	fence, nft, policy, now := nftFixture(t, ExitSide)
	fence.id = routes.id
	nft.target = fence.tableName(plan.Owner.LinkID)
	const index = 92
	fence.link = func(_ context.Context, owner Owner, tunnel Tunnel) (int, error) {
		if owner != plan.Owner || tunnel != plan.Tunnel {
			return 0, ErrNativeGREConflict
		}
		return index, nil
	}
	runtime, err := OpenRecoveredExecutor(ctx, routes.local, &fakeKernel{}, fence,
		initializeTestJournal(t, routes.id), routes.id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.journal.release)
	runtime.Executor.now = func() time.Time { return *now }

	table := nftFakeTable{cap: nftCapsule{Plan: policy, State: nftStaged}, handle: 1, marker: fence.tableMarker()}
	nft.tables[nft.target] = table
	if err := routes.PrepareOwnedRoutes(ctx, plan, index); err != nil {
		t.Fatal(err)
	}
	record := Record{Owner: plan.Owner, Phase: Preparing, ValidUntil: policy.ValidUntil}
	if err := storeInventoryJournalRecord(ctx, runtime.journal, record); err != nil {
		t.Fatal(err)
	}
	record.Phase, record.ProbeSHA = Prepared, [32]byte{1}
	if err := storeInventoryJournalRecord(ctx, runtime.journal, record); err != nil {
		t.Fatal(err)
	}
	if phase == Active {
		record.Phase = Opening
		if err := storeInventoryJournalRecord(ctx, runtime.journal, record); err != nil {
			t.Fatal(err)
		}
		table.cap.State, table.cap.IfIndex = nftOpened, index
		table.cap.Cutoff, table.lease = policy.ValidUntil.Truncate(time.Second), true
		nft.tables[nft.target] = table
		record.Phase = Active
		if err := storeInventoryJournalRecord(ctx, runtime.journal, record); err != nil {
			t.Fatal(err)
		}
	}
	return inventoryJournalFixture{
		runtime: runtime, routes: routes, kernel: kernel, nft: nft, now: now, record: record,
		drawing: Drawing{Netlink: plan, Fence: policy},
	}
}

func storeInventoryJournalRecord(ctx context.Context, journal *fileJournal, record Record) error {
	slot := record.Owner.Slot
	unlock, err := journal.Lock(ctx, slot)
	if err != nil {
		return err
	}
	defer unlock()
	return journal.Store(ctx, slot, record)
}

func (f inventoryJournalFixture) check(t *testing.T, d Drawing, phase Phase, want error) {
	t.Helper()
	routeWrites, nftWrites := len(f.kernel.writes), len(f.nft.writes)
	err := f.runtime.CheckInventoryOwner(t.Context(), f.routes, d, phase)
	if !errors.Is(err, want) || len(f.kernel.writes) != routeWrites || len(f.nft.writes) != nftWrites {
		t.Fatalf("phase %d: want %v with no kernel writes, got %v", phase, want, err)
	}
}

func TestInventoryJournalLossDoesNotRunRecovery(t *testing.T) {
	f := newInventoryJournalFixture(t, Active)
	j := f.runtime.journal
	path := filepath.Join(j.path, journalFile)
	if err := os.Rename(path, path+".hidden"); err != nil {
		t.Fatal(err)
	}
	before := j.head
	f.check(t, f.drawing, Active, ErrJournalUnavailable)
	slot := f.record.Owner.Slot
	unlock, err := j.Lock(t.Context(), slot)
	if err != nil {
		t.Fatal("diagnostic read latched a recovery failure")
	}
	defer unlock()
	_, err = f.runtime.Executor.loadInventory(t.Context(), slot)
	if !errors.Is(err, ErrJournalUnavailable) || j.head != before || j.failed || len(f.nft.writes) != 0 {
		t.Fatal("diagnostics invoked recovery or accepted loss")
	}
	_, err = f.runtime.Executor.load(t.Context(), slot)
	if !errors.Is(err, ErrJournalUnavailable) || !j.failed || len(f.nft.writes) != 1 {
		t.Fatal("operational loss no longer fences traffic")
	}
}
