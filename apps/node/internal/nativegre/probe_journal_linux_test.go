package nativegre

import (
	"errors"
	"testing"
)

func probeJournalRecord(t *testing.T, f fixture, phase Phase, sha [32]byte, witness ProbeWitness) Record {
	t.Helper()
	record := journalRecord(t, f, phase)
	record.ProbeSHA = sha
	record.ProbeFence = witness
	return record
}

func probeJournalStore(t *testing.T, path string, id JournalIdentity, record Record) {
	t.Helper()
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	if err := storeInventoryJournalRecord(t.Context(), j, record); err != nil {
		t.Fatal(err)
	}
}

func TestFileJournalProbeProofSurvivesReopenAndInvalidation(t *testing.T) {
	f, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	sha := [32]byte{7, 11, 19}
	witness := ProbeWitness{TableHandle: 41, InterfaceIndex: 17}
	prepared := probeJournalRecord(t, f, Prepared, sha, witness)

	probeJournalStore(t, path, id, journalRecord(t, f, Preparing))
	probeJournalStore(t, path, id, probeJournalRecord(t, f, Prepared, [32]byte{}, ProbeWitness{}))
	probeJournalStore(t, path, id, prepared)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadTestRecord(t, j, prepared.Owner.Slot)
	j.release()
	if got.ProbeSHA != sha || got.ProbeFence != witness {
		t.Fatalf("reopened proof changed: sha=%v witness=%+v", got.ProbeSHA, got.ProbeFence)
	}

	cleared := prepared
	cleared.ProbeSHA = [32]byte{}
	cleared.ProbeFence = ProbeWitness{}
	probeJournalStore(t, path, id, cleared)
	j, err = lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	got = loadTestRecord(t, j, prepared.Owner.Slot)
	j.release()
	if got.ProbeSHA != ([32]byte{}) || got.ProbeFence != (ProbeWitness{}) {
		t.Fatal("journal invalidation did not survive reopen")
	}
}

func TestFileJournalProbeProofCannotBeSubstitutedOnOpeningOrActive(t *testing.T) {
	f, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	sha := [32]byte{23, 29, 31}
	witness := ProbeWitness{TableHandle: 43, InterfaceIndex: 19}
	prepared := probeJournalRecord(t, f, Prepared, sha, witness)
	probeJournalStore(t, path, id, journalRecord(t, f, Preparing))
	probeJournalStore(t, path, id, probeJournalRecord(t, f, Prepared, [32]byte{}, ProbeWitness{}))
	probeJournalStore(t, path, id, prepared)

	opening := prepared
	opening.Phase = Opening
	opening.ProbeFence = ProbeWitness{TableHandle: 47, InterfaceIndex: 19}
	if err := probeJournalStoreExpectError(t, path, id, opening); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("Opening accepted a substituted fence: %v", err)
	}
	opening = prepared
	opening.Phase = Opening
	opening.ProbeSHA = [32]byte{37, 41, 43}
	if err := probeJournalStoreExpectError(t, path, id, opening); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("Opening accepted a substituted probe hash: %v", err)
	}

	opening = prepared
	opening.Phase = Opening
	probeJournalStore(t, path, id, opening)
	active := opening
	active.Phase = Active
	active.ProbeFence = ProbeWitness{TableHandle: 53, InterfaceIndex: 19}
	if err := probeJournalStoreExpectError(t, path, id, active); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("Active accepted a substituted fence: %v", err)
	}
	active = opening
	active.Phase = Active
	active.ProbeSHA = [32]byte{59, 61, 67}
	if err := probeJournalStoreExpectError(t, path, id, active); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("Active accepted a substituted probe hash: %v", err)
	}

	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadTestRecord(t, j, prepared.Owner.Slot)
	j.release()
	if got.Phase != Opening || got.ProbeSHA != sha || got.ProbeFence != witness {
		t.Fatal("rejected substitution changed the durable proof")
	}
}

func TestFileJournalLegacyClosedProbeProofIsZero(t *testing.T) {
	f, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	closed := probeJournalRecord(t, f, Closed, [32]byte{}, ProbeWitness{})
	probeJournalStore(t, path, id, closed)

	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	got := loadTestRecord(t, j, closed.Owner.Slot)
	j.release()
	if got.Phase != Closed || got.ProbeSHA != ([32]byte{}) || got.ProbeFence != (ProbeWitness{}) {
		t.Fatal("legacy closed record did not retain zero probe proof")
	}
}

func probeJournalStoreExpectError(t *testing.T, path string, id JournalIdentity, record Record) error {
	t.Helper()
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	unlock, err := j.Lock(t.Context(), record.Owner.Slot)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	return j.Store(t.Context(), record.Owner.Slot, record)
}
