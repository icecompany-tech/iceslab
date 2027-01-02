package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// checkAWGGrantMembership proves that a newly introduced product denial takes
// effect only when the user actually joins its squad, while the original squad
// memberships survive the real operator update and a revoked AWG grant is not
// silently restored when the user leaves again.
func checkAWGGrantMembership(t *testing.T, f productAccessOperator, d awgdevices.Device, route panelapp.AWGPeerRoute, group uuid.UUID, revision int64) int64 {
	t.Helper()
	newGroup := uuid.New()
	assignment := uuid.New()
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'awg-membership-deny',now())", newGroup)
	f.cleanup(func() {
		f.exec("DELETE FROM panel.product_access_assignments WHERE id=$1", assignment)
		f.exec("DELETE FROM group_members WHERE group_id=$1", newGroup)
		f.exec("DELETE FROM groups WHERE id=$1", newGroup)
	})
	status, _ := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignment.String(), map[string]any{
		"productId": route.ProductID, "squadId": newGroup, "expectedVersion": 0, "denied": true, "revoked": false,
	}, f.origin)
	if status != http.StatusOK {
		t.Fatalf("new squad product denial status %d", status)
	}
	var original []uuid.UUID
	hasOriginalGroup := false
	rows, err := f.pool.Query(f.ctx, "SELECT group_id FROM group_members WHERE user_id=$1 ORDER BY group_id", d.OwnerID)
	if err != nil {
		t.Fatal("read original group memberships")
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal("scan original group membership")
		}
		if id == group {
			hasOriginalGroup = true
		}
		original = append(original, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal("iterate original group memberships")
	}
	rows.Close()
	if !hasOriginalGroup {
		t.Fatal("expected original squad membership is missing")
	}
	for _, id := range original {
		if id == newGroup {
			t.Fatal("new denial squad already belonged to the user")
		}
	}
	set := func(ids []uuid.UUID) {
		t.Helper()
		status, _ := f.request(t, true, http.MethodPut, "/api/users/"+d.OwnerID.String(), map[string]any{"groupIds": ids}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("change AWG squad membership status %d", status)
		}
	}
	// An in-progress membership edit must prevent even the first grant.
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("begin membership edit")
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	if err := subscribers.LockMembership(f.ctx, tx, d.OwnerID); err != nil {
		t.Fatal("lock AWG membership")
	}
	expectAWGGrantStaleAssign(t, f, d, route, revision)
	if err := tx.Rollback(f.ctx); err != nil {
		t.Fatal("end membership edit")
	}
	version := awgGrantAssign(t, f, d, route, revision)
	set(append(append([]uuid.UUID(nil), original...), newGroup))
	set(original)
	version++
	awgGrantRead(t, f, d, version, "revoked")
	// Remove the denial itself before testing pure loss of AWG entry
	// permission. A harmless extra squad must preserve the same grant.
	expectAWGGrantStatus(t, f, true, http.MethodPut, "/api/product-access/assignments/"+assignment.String(), map[string]any{
		"productId": route.ProductID, "squadId": newGroup, "expectedVersion": 1, "denied": true, "revoked": true,
	}, f.origin, http.StatusOK)
	version = awgGrantAssign(t, f, d, route, version)
	f.exec("UPDATE nodes SET status='offline' WHERE id=$1", route.Peer.NodeID)
	set(append(append([]uuid.UUID(nil), original...), newGroup))
	awgGrantRead(t, f, d, version, "assigned")
	expectAWGGrantStaleAssign(t, f, d, route, version)
	f.exec("UPDATE nodes SET status='online' WHERE id=$1", route.Peer.NodeID)
	awgGrantRead(t, f, d, version, "assigned")
	set([]uuid.UUID{newGroup})
	set(original)
	version++
	awgGrantRead(t, f, d, version, "revoked")
	return version
}
