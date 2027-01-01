package parity_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func t2717AssertRegistryAbort(t *testing.T, f productAccessOperator, assignment uuid.UUID, rows [2]t2714Account) {
	t.Helper()
	if assignment == uuid.Nil || rows[0].User == uuid.Nil || rows[1].User == uuid.Nil || rows[0].User == rows[1].User {
		t.Fatal("registry rollback requires an assignment and two distinct fixture owners")
	}
	t2714AssertAccounts(t, f, rows, "active")
	var ready bool
	err := f.pool.QueryRow(f.ctx, `SELECT EXISTS (
		SELECT FROM panel.product_access_assignments a
		JOIN panel.exit_leases l ON l.id=a.lease_id
		JOIN panel.product_access_personal_receipts r ON r.assignment_id=a.id AND r.lease_id=l.id
		WHERE a.id=$1 AND a.user_id=$2 AND a.version=2 AND NOT a.denied AND NOT a.revoked
		AND l.resource_scope='personal' AND l.state='active'
		AND r.user_id=a.user_id AND r.assignment_version=2 AND r.active AND NOT r.pending
	)`, assignment, rows[0].User).Scan(&ready)
	if err != nil || !ready {
		t.Fatal("registry rollback requires A's active v2 assignment and receipt")
	}
	before := t2717ReadRegistryAbortState(t, f, assignment, rows)

	name := "t2717_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	function := name + "_fn"
	trigger := name + "_trg"
	cleanup := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := f.pool.Exec(ctx, fmt.Sprintf(`
			DROP TRIGGER IF EXISTS %s ON panel.product_access_assignments;
			DROP FUNCTION IF EXISTS panel.%s();
			DROP SEQUENCE IF EXISTS panel.%s;
		`, trigger, function, name))
		return err
	}

	var priorAudit, priorJob int64
	err = f.pool.QueryRow(f.ctx, `SELECT
		(SELECT COALESCE(max(id),0) FROM admin_audit_events WHERE target_id=$1),
		(SELECT COALESCE(max(id),0) FROM panel.river_job
		 WHERE kind='membership_reconcile' AND args->>'userId'=$2)`, assignment, rows[0].User.String()).
		Scan(&priorAudit, &priorJob)
	if err != nil {
		t.Fatal("read registry rollback effect baseline")
	}
	// The deferred trigger only fires for A's revoke. The sequence increment
	// survives rollback and proves the transaction reached all three writes.
	_, err = f.pool.Exec(f.ctx, fmt.Sprintf(`
		CREATE SEQUENCE panel.%s;
		CREATE FUNCTION panel.%s() RETURNS trigger LANGUAGE plpgsql AS $t2717$
		BEGIN
			IF NOT EXISTS (
				SELECT FROM panel.product_access_assignments
				WHERE id=NEW.id AND user_id=NEW.user_id AND version=3 AND revoked
			) OR NOT EXISTS (
				SELECT FROM admin_audit_events WHERE id>%d AND target_id=NEW.id
				AND action='settings.update' AND target_label='personal source' AND outcome='ok'
			) OR NOT EXISTS (
				SELECT FROM panel.river_job WHERE id>%d AND kind='membership_reconcile'
				AND args->>'userId'=NEW.user_id::text
			) THEN
				RAISE EXCEPTION 'registry revoke had missing transaction effects';
			END IF;
			PERFORM nextval('panel.%s');
			RAISE EXCEPTION 'synthetic registry commit failure' USING ERRCODE='P0001';
		END;
		$t2717$;
		CREATE CONSTRAINT TRIGGER %s AFTER UPDATE ON panel.product_access_assignments
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
		WHEN (NEW.id='%s'::uuid AND NEW.user_id='%s'::uuid
		      AND OLD.version=2 AND NEW.version=3 AND NOT OLD.revoked AND NEW.revoked)
		EXECUTE FUNCTION panel.%s();
	`, name, function, priorAudit, priorJob, name, trigger, assignment, rows[0].User, function))
	if err != nil {
		t.Fatal("install registry commit failure fixture")
	}
	cleaned := false
	defer func() {
		if !cleaned && cleanup() != nil {
			t.Error("clean registry commit failure fixture")
		}
	}()

	path := "/api/product-access/assignments/" + assignment.String() + "/personal-source"
	code, reply := f.request(t, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin)
	if code != http.StatusInternalServerError || responseError(reply) != "INTERNAL_ERROR" {
		t.Fatalf("injected registry revoke returned HTTP %d", code)
	}
	var reachedOnce bool
	if err := f.pool.QueryRow(f.ctx, "SELECT is_called AND last_value=1 FROM panel."+name).Scan(&reachedOnce); err != nil || !reachedOnce {
		t.Fatal("registry revoke did not reach the deferred commit failure exactly once")
	}
	if err := cleanup(); err != nil {
		t.Fatal("remove registry commit failure fixture before retry")
	}
	cleaned = true

	after := t2717ReadRegistryAbortState(t, f, assignment, rows)
	if before.fingerprint != after.fingerprint {
		t.Fatal("failed registry revoke changed durable state")
	}
	if !reflect.DeepEqual(before.productAccess, after.productAccess) {
		t.Fatal("failed registry revoke changed the operator product access view")
	}
	t2714AssertAccounts(t, f, rows, "active")
}

type t2717RegistryAbortState struct {
	fingerprint   string
	productAccess map[string]any
}

func t2717ReadRegistryAbortState(t *testing.T, f productAccessOperator, assignment uuid.UUID, rows [2]t2714Account) t2717RegistryAbortState {
	t.Helper()
	code, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if code != http.StatusOK {
		t.Fatalf("read registry product access: HTTP %d", code)
	}
	owners := []uuid.UUID{rows[0].User, rows[1].User}
	leaseOwners := []string{rows[0].User.String(), rows[1].User.String()}
	var fingerprint string
	// Fingerprint the writes in scope without disclosing credentials or
	// including device usage metadata updated by the running subscription relay.
	err := f.pool.QueryRow(f.ctx, `
		WITH owners_leases AS (
			SELECT l.*, l.xmin::text AS row_version FROM panel.exit_leases l WHERE l.user_id=ANY($3::text[])
		)
		SELECT encode(sha256(convert_to(jsonb_build_object(
			'rights', (SELECT jsonb_agg(jsonb_build_array(to_jsonb(a), a.xmin::text) ORDER BY a.id)
				FROM panel.product_access_assignments a WHERE a.id=$1 OR a.user_id=ANY($2::uuid[])),
			'membership', (SELECT jsonb_agg(to_jsonb(m) ORDER BY m.user_id,m.group_id)
				FROM group_members m WHERE m.user_id=ANY($2::uuid[])),
			'users', (SELECT jsonb_agg(jsonb_build_array(to_jsonb(u), u.xmin::text) ORDER BY u.id)
				FROM users u WHERE u.id=ANY($2::uuid[])),
			'traffic', (SELECT jsonb_agg(jsonb_build_array(to_jsonb(q), q.xmin::text) ORDER BY q.user_id)
				FROM user_traffic q WHERE q.user_id=ANY($2::uuid[])),
			'devices', (SELECT jsonb_agg(jsonb_build_array(d.id,d.user_id,d.hwid,d.first_seen_at,d.label) ORDER BY d.id)
				FROM hwid_user_devices d WHERE d.user_id=ANY($2::uuid[])),
			'leases', (SELECT jsonb_agg(to_jsonb(l) ORDER BY l.id) FROM owners_leases l),
			'claims', (SELECT jsonb_agg(jsonb_build_array(to_jsonb(c),c.xmin::text) ORDER BY c.lease_id,c.public_ip)
				FROM panel.exit_lease_address_claims c JOIN owners_leases l ON l.id=c.lease_id),
			'receipts', (SELECT jsonb_agg(jsonb_build_array(to_jsonb(r),r.xmin::text) ORDER BY r.user_id,r.node_id)
				FROM panel.product_access_personal_receipts r WHERE r.user_id=ANY($2::uuid[]) OR r.assignment_id=$1),
			'jobs', (SELECT jsonb_agg(jsonb_build_array(j.id,j.kind,j.queue,j.args) ORDER BY j.id)
				FROM panel.river_job j WHERE j.args->>'userId'=ANY($3::text[])),
			'audit', (SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id)
				FROM admin_audit_events e WHERE e.target_id=$1 OR e.target_id=ANY($2::uuid[]))
		)::text,'UTF8')),'hex')
	`, assignment, owners, leaseOwners).Scan(&fingerprint)
	if err != nil {
		t.Fatal("read durable registry rollback state")
	}
	return t2717RegistryAbortState{fingerprint: fingerprint, productAccess: body}
}
