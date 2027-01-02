package parity_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func assertDedicatedOperatorEvents(t *testing.T, f productAccessOperator, assignment uuid.UUID, want int) {
	t.Helper()
	var total, exact int
	err := f.pool.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER (
    WHERE detail='{"changed":["productAccess.dedicatedNode"]}'::jsonb AND outcome='ok')
   FROM admin_audit_events
  WHERE target_id=$1 AND action='settings.update' AND target_label='dedicated node'`, assignment).Scan(&total, &exact)
	if err != nil || total != want || exact != want {
		t.Fatalf("dedicated audit events: total=%d exact=%d want=%d", total, exact, want)
	}
}

// The parity runner owns a fresh database. Reject just this operation's
// audit entry after the lease, assignment and jobs have been written.
func checkDedicatedAuditRollback(t *testing.T, f productAccessOperator, path string, body map[string]any) {
	t.Helper()
	jobs := riverJobMaxID(t, f.pool)
	f.exec(`ALTER TABLE admin_audit_events ADD CONSTRAINT e4_reject_dedicated
   CHECK (action <> 'settings.update' OR target_label <> 'dedicated node') NOT VALID`)
	defer f.exec("ALTER TABLE admin_audit_events DROP CONSTRAINT e4_reject_dedicated")
	status, _ := f.request(t, true, http.MethodPut, path, body, f.origin)
	if status != http.StatusInternalServerError || riverJobMaxID(t, f.pool) != jobs {
		t.Fatalf("dedicated audit refusal must roll back work: HTTP %d", status)
	}
}
