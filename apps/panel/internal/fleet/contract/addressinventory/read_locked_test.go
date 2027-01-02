package addressinventory

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestInventoryFromRowAppliesFreshnessAtReadTime(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	node := uuid.New()
	snapshot := wire.AddressSnapshot{
		Schema:     1,
		NodeID:     node.String(),
		Generation: uuid.New().String(),
		Revision:   "7",
		ObservedAt: now.Add(-time.Second).Format(time.RFC3339Nano),
		Addresses:  []wire.AddressObservation{},
		Routes:     []wire.AddressRoute{},
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}

	ready, exists, err := inventoryFromRow(node, now, true, false, false, 4, raw, "{}", "{}")
	if err != nil {
		t.Fatalf("fresh row: %v", err)
	}
	if !exists || ready.Status != "ready" || ready.Generation != snapshot.Generation || ready.Revision != "7" || ready.ExpectationVersion != "4" {
		t.Fatalf("fresh row = %#v, exists=%v", ready, exists)
	}

	// A later decision timestamp must re-evaluate the same locked row instead of
	// trusting a status calculated before the transaction acquired its locks.
	stale, exists, err := inventoryFromRow(node, now.Add(MaxAge), true, false, false, 4, raw, "{}", "{}")
	if err != nil {
		t.Fatalf("stale row at decision time: %v", err)
	}
	if !exists || stale.Status != "stale" {
		t.Fatalf("expired row = %#v, exists=%v", stale, exists)
	}
}

func TestInventoryFromRowKeepsUnsupportedAndRejectsCorruptRelations(t *testing.T) {
	node := uuid.New()
	unsupported, exists, err := inventoryFromRow(node, time.Now(), true, true, false, 0, nil, "{}", "{}")
	if err != nil {
		t.Fatalf("unsupported row: %v", err)
	}
	if !exists || unsupported.Status != "unsupported" {
		t.Fatalf("unsupported row = %#v, exists=%v", unsupported, exists)
	}

	if _, _, err := inventoryFromRow(node, time.Now(), true, false, false, 0, []byte(`{"schema":1}`), "not-json", "{}"); err == nil {
		t.Fatal("corrupt expectations unexpectedly accepted")
	}
}

func TestReadAddressInventoryLockedLocksAllDecisionInputs(t *testing.T) {
	raw, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}
	query := string(raw)
	start := strings.Index(query, "-- name: ReadAddressInventoryLocked :one")
	if start < 0 {
		t.Fatal("ReadAddressInventoryLocked query is missing")
	}
	marker := "-- name: ReadAddressInventoryLocked :one"
	rest := query[start+len(marker):]
	end := strings.Index(rest, "-- name: ")
	if end < 0 {
		t.Fatal("ReadAddressInventoryLocked query has no following query")
	}
	locked := rest[:end]
	if strings.Count(locked, "FOR SHARE") != 3 {
		t.Fatalf("locked query must retain node, inventory, and expectation locks; got %d FOR SHARE clauses", strings.Count(locked, "FOR SHARE"))
	}
	if !strings.Contains(locked, "first_confirmed_ips") || !strings.Contains(locked, "node_address_expectations") {
		t.Fatal("locked query does not include baseline and expectation inputs")
	}
}
