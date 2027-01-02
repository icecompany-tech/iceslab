package nativegre

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"
)

type inventoryOwnerJournal struct {
	t       *testing.T
	records map[Slot]Record
	locked  Slot
	loads   []Slot
	lockErr error
	loadErr error
	onLoad  func(Slot)
}

func (j *inventoryOwnerJournal) Lock(_ context.Context, slot Slot) (func(), error) {
	if j.locked != (Slot{}) {
		j.t.Fatal("inventory tried to lock another slot before unlocking")
	}
	if j.lockErr != nil {
		return nil, j.lockErr
	}
	j.locked = slot
	return func() { j.locked = Slot{} }, nil
}

func (j *inventoryOwnerJournal) Load(_ context.Context, slot Slot) (Record, error) {
	if j.locked != slot {
		j.t.Fatal("inventory read outside the slot lock")
	}
	j.loads = append(j.loads, slot)
	if j.onLoad != nil {
		j.onLoad(slot)
	}
	return j.records[slot], j.loadErr
}

func (j *inventoryOwnerJournal) Store(context.Context, Slot, Record) error {
	j.t.Fatal("inventory wrote the journal")
	return errFixtureFailure
}

func TestCheckInventoryOwners(t *testing.T) {
	active := func(r *Record, s *NativeGREInventory, _ *inventoryOwnerJournal) {
		r.Phase = Active
		r.ProbeSHA[0] = 1
		r.ProbeFence = ProbeWitness{TableHandle: 1, InterfaceIndex: 7}
		until := r.ValidUntil.UTC().Truncate(time.Second)
		s.Managed[0].ActiveUntil = &until
	}
	for _, tc := range []struct {
		name   string
		change func(*Record, *NativeGREInventory, *inventoryOwnerJournal)
		valid  bool
	}{
		{name: "prepared", valid: true},
		{name: "current permit", valid: true, change: active},
		{name: "prepared permit", change: func(r *Record, s *NativeGREInventory, j *inventoryOwnerJournal) { active(r, s, j); r.Phase = Prepared }},
		{name: "wrong cutoff", change: func(r *Record, s *NativeGREInventory, j *inventoryOwnerJournal) {
			active(r, s, j)
			r.ValidUntil = r.ValidUntil.Add(time.Second)
		}},
		{name: "missing witness", change: func(r *Record, s *NativeGREInventory, j *inventoryOwnerJournal) {
			active(r, s, j)
			r.ProbeFence = ProbeWitness{}
		}},
		{name: "missing proof", change: func(r *Record, s *NativeGREInventory, j *inventoryOwnerJournal) {
			active(r, s, j)
			r.ProbeSHA = [32]byte{}
		}},
		{name: "expired permit", change: func(r *Record, s *NativeGREInventory, j *inventoryOwnerJournal) {
			r.ValidUntil = s.ObservedAt.Truncate(time.Second)
			active(r, s, j)
		}},
		{name: "opening", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Phase = Opening }, valid: true},
		{name: "active", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Phase = Active }, valid: true},
		{name: "preparing", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Phase = Preparing }},
		{name: "closing", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Phase = Closing }},
		{name: "closed", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Phase = Closed }},
		{name: "expired", change: func(r *Record, s *NativeGREInventory, _ *inventoryOwnerJournal) { r.ValidUntil = s.ObservedAt }},
		{name: "missing", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { *r = Record{} }},
		{name: "journal generation", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Owner.Generation = testID(80) }},
		{name: "snapshot generation", change: func(_ *Record, s *NativeGREInventory, _ *inventoryOwnerJournal) { s.Generation = testID(80) }},
		{name: "attempt", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Owner.AttemptID = testID(80) }},
		{name: "revision", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Owner.Revision++ }},
		{name: "digest", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Owner.Digest[0]++ }},
		{name: "slot", change: func(r *Record, _ *NativeGREInventory, _ *inventoryOwnerJournal) { r.Owner.Namespace++ }},
		{name: "stale snapshot", change: func(_ *Record, s *NativeGREInventory, _ *inventoryOwnerJournal) {
			s.ObservedAt = s.ObservedAt.Add(-NativeGREInventoryMaxAge)
		}},
		{name: "lock error", change: func(_ *Record, _ *NativeGREInventory, j *inventoryOwnerJournal) { j.lockErr = errFixtureFailure }},
		{name: "load error", change: func(_ *Record, _ *NativeGREInventory, j *inventoryOwnerJournal) { j.loadErr = errFixtureFailure }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			control, journal, record, snapshot := inventoryOwnerFixture(t, &now)
			slot := record.Owner.Slot
			if tc.change != nil {
				tc.change(&record, &snapshot, journal)
			}
			journal.records[slot] = record
			err := control.CheckInventoryOwners(t.Context(), snapshot)
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrNativeGREUnready) {
				t.Fatalf("unexpected owner check result: %v", err)
			}
			if journal.locked != (Slot{}) || tc.valid && !slices.Equal(journal.loads, []Slot{slot}) {
				t.Fatal("owner check did not read and release the exact journal slot")
			}
		})
	}
}

func TestCheckInventoryOwnersAcrossSlots(t *testing.T) {
	now := time.Now().UTC()
	control, journal, record, snapshot := inventoryOwnerFixture(t, &now)
	first := record.Owner.Slot
	record.Owner.LinkID = testID(90)
	second := record.Owner.Slot
	journal.records[second] = record
	claim := snapshot.Managed[0]
	claim.LinkID = second.LinkID
	snapshot.Managed = append(snapshot.Managed, claim)

	if err := control.CheckInventoryOwners(t.Context(), snapshot); err != nil || !slices.Equal(journal.loads, []Slot{first, second}) {
		t.Fatalf("two live owners were not checked: %v", err)
	}
	delete(journal.records, second)
	if err := control.CheckInventoryOwners(t.Context(), snapshot); !errors.Is(err, ErrNativeGREUnready) {
		t.Fatalf("missing second owner was accepted: %v", err)
	}
	journal.records[second] = record
	journal.onLoad = func(slot Slot) {
		if slot == second {
			now = journal.records[first].ValidUntil
		}
	}
	record.ValidUntil = record.ValidUntil.Add(time.Second)
	journal.records[second] = record
	if err := control.CheckInventoryOwners(t.Context(), snapshot); !errors.Is(err, ErrNativeGREUnready) {
		t.Fatalf("first owner expired during the second read: %v", err)
	}
}

func inventoryOwnerFixture(t *testing.T, now *time.Time) (*Control, *inventoryOwnerJournal, Record, NativeGREInventory) {
	t.Helper()
	fixture := testFixture()
	h := newTestControl(t, &fixture, EntrySide)
	executor := h.control.executor
	executor.now = func() time.Time { return *now }
	owner, _, err := executor.identify(fixture.plan)
	if err != nil {
		t.Fatal(err)
	}
	record := Record{Owner: owner, Phase: Prepared, ValidUntil: now.Add(3 * time.Second)}
	journal := &inventoryOwnerJournal{t: t, records: map[Slot]Record{owner.Slot: record}}
	executor.journal = journal
	snapshot := NativeGREInventory{
		NodeID: owner.NodeID, Generation: owner.Generation, ObservedAt: *now,
		Managed: []NativeGREManagedClaim{{
			LinkID: owner.LinkID, AttemptID: owner.AttemptID, Revision: fixture.plan.Revision,
			PlanSHA256: hex.EncodeToString(owner.Digest[:]),
		}},
	}
	return h.control, journal, record, snapshot
}
