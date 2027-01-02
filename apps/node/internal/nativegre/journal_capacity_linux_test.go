//go:build linux

package nativegre

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func capacityBoundarySnapshot(t *testing.T, f fixture) (journalSnapshot, int) {
	t.Helper()
	base := journalRecord(t, f, Preparing)
	limit := maxJournalBytes - sha256.Size
	reserve := journalGrowthReserve + journalRouteACKReserve + journalRouteIntentReserve
	filler := strings.Repeat("p", 2048)
	base.Projection = filler
	probe, err := json.Marshal(journalSnapshot{Version: 1, Identity: JournalIdentity{}, Records: []Record{base}})
	if err != nil {
		t.Fatal(err)
	}
	fixed := len(probe) - len(filler)
	base.Projection = strings.Repeat("p", limit-fixed-reserve+1)
	snapshot := journalSnapshot{Version: 1, Identity: JournalIdentity{}, Records: []Record{base}}
	body, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > limit || limit-len(body) >= reserve {
		t.Fatal("capacity boundary did not leave the requested growth reserve")
	}
	return snapshot, len(body)
}

func TestJournalCapacityDoesNotMarkFailed(t *testing.T) {
	f, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	losses := 0
	j.onLoss = func() error {
		losses++
		return nil
	}
	if _, err := j.read(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(path, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, bodyLength := capacityBoundarySnapshot(t, f)
	snapshot.Identity = id
	if bodyLength+sha256.Size > maxJournalBytes {
		t.Fatal("boundary snapshot unexpectedly exceeds journal capacity")
	}
	reserve := journalReserveForStore(false, Record{}, snapshot.Records[0], snapshot)
	if err := j.write(snapshot, reserve); !errors.Is(err, ErrJournalCapacity) {
		t.Fatalf("expected capacity error, got %v", err)
	}
	if j.failed || losses != 0 {
		t.Fatal("capacity rejection marked a checked journal as failed")
	}
	after, err := os.ReadFile(filepath.Join(path, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("capacity rejection changed the journal")
	}
	if _, err := j.Load(t.Context(), Slot{Namespace: id.Namespace, NodeID: id.NodeID, LinkID: testID(99)}); err != nil {
		t.Fatal(err)
	}
}

func TestJournalCapacityReserveForRetiredOwner(t *testing.T) {
	f, _, _, _ := journalFixture()
	closed := journalRecord(t, f, Closed)
	active := journalRecord(t, f, Preparing)
	active.Owner.Revision++
	snapshot := journalSnapshot{Records: []Record{active}}
	active.Projection = "projection"
	snapshot.Records[0] = active
	want := journalGrowthReserve + journalRouteACKReserve + journalRouteIntentReserve
	if got := journalReserveForStore(true, closed, active, snapshot); got != want {
		t.Fatalf("retired owner reuse reserve=%d, want %d", got, want)
	}
	active.RouteIntent = "intent"
	snapshot.Records[0] = active
	if got := journalReserveForStore(true, closed, active, snapshot); got != journalGrowthReserve+journalRouteACKReserve {
		t.Fatalf("intent-bearing reuse reserve=%d, want %d", got, journalGrowthReserve+journalRouteACKReserve)
	}
	if got := journalReserveForStore(true, active, active, snapshot); got != 0 {
		t.Fatalf("ordinary update reserve=%d, want 0", got)
	}
	if got := journalReserveForStore(true, active, closed, journalSnapshot{Records: []Record{closed}}); got != 0 {
		t.Fatalf("existing deletion reserve=%d, want 0", got)
	}
}

func TestJournalLossStillMarksFailed(t *testing.T) {
	_, id, _, _ := journalFixture()
	path := initializeTestJournal(t, id)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer j.release()
	losses := 0
	j.onLoss = func() error {
		losses++
		return nil
	}
	if _, err := j.read(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(path, journalFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := j.read(); !errors.Is(err, ErrJournalUnavailable) {
		t.Fatalf("expected loss error, got %v", err)
	}
	if !j.failed || losses != 1 {
		t.Fatal("real journal loss did not mark the journal failed")
	}
}
