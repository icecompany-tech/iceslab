package exitrights

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

func TestSharedXrayPoolIDIsProductScoped(t *testing.T) {
	product := uuid.New()
	want := uuid.NewSHA1(product, []byte("iceslab/shared/xray/v1")).String()
	if got := SharedXrayPoolID(product); got != want {
		t.Fatalf("pool id = %q, want %q", got, want)
	}
	if got := SharedXrayPoolID(uuid.New()); got == want {
		t.Fatal("different products unexpectedly share a pool id")
	}
}

func TestFindSharedAssignmentRequiresOneExactProductAssignment(t *testing.T) {
	poolID := uuid.NewString()
	userID, productID := uuid.New(), uuid.New()
	rows := []sqlcgen.PanelSharedExitAssignment{{
		PoolID: poolID, UserID: userID.String(), SquadID: uuid.New().String(), Product: productID.String(), CandidateID: "address-a",
	}}
	got, err := findSharedAssignment(rows, poolID, userID, productID)
	if err != nil || got.CandidateID != "address-a" {
		t.Fatalf("assignment=%+v err=%v", got, err)
	}

	rows[0].Product = uuid.New().String()
	if _, err := findSharedAssignment(rows, poolID, userID, productID); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("wrong product err=%v, want ErrNoAccess", err)
	}

	rows[0].Product = productID.String()
	rows = append(rows, rows[0])
	if _, err := findSharedAssignment(rows, poolID, userID, productID); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate user err=%v, want ErrConflict", err)
	}
}

func TestFindSharedCandidateRequiresExactNodeAndUniqueIdentity(t *testing.T) {
	poolID := uuid.NewString()
	nodeID := uuid.New()
	rows := []sqlcgen.ListSharedCandidatesRow{{
		PoolID: poolID, CandidateID: "address-a", NodeID: nodeID.String(), PublicIp: "8.8.8.8", Healthy: true, Confirmed: true,
	}}
	got, err := findSharedCandidateRow(rows, poolID, "address-a", nodeID)
	if err != nil || got.PublicIp != "8.8.8.8" {
		t.Fatalf("candidate=%+v err=%v", got, err)
	}

	if _, err := findSharedCandidateRow(rows, poolID, "address-a", uuid.New()); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("wrong node err=%v, want ErrNoAccess", err)
	}

	rows = append(rows, rows[0])
	if _, err := findSharedCandidateRow(rows, poolID, "address-a", nodeID); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate candidate err=%v, want ErrConflict", err)
	}
}

func TestReadSharedPoolRevisionIsNonLocking(t *testing.T) {
	raw, err := os.ReadFile("queries.sql")
	if err != nil {
		t.Fatalf("read queries.sql: %v", err)
	}
	query := string(raw)
	marker := "-- name: ReadSharedPoolRevision :one"
	start := strings.Index(query, marker)
	if start < 0 {
		t.Fatal("ReadSharedPoolRevision query is missing")
	}
	end := strings.Index(query[start+len(marker):], "-- name: ")
	if end < 0 {
		t.Fatal("ReadSharedPoolRevision query has no following query")
	}
	locked := query[start : start+len(marker)+end]
	if strings.Contains(locked, "FOR UPDATE") || strings.Contains(locked, "FOR SHARE") {
		t.Fatalf("revision query unexpectedly locks rows: %s", locked)
	}
}
