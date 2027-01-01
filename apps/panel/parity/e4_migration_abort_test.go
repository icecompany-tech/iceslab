package parity_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type t271MigrationState struct {
	DB            string
	ProductAccess map[string]any
	UserA         t27UserState
	UserB         t27UserState
}

func t271AssertMigrationAbort(t *testing.T, f productAccessOperator, productID, assignmentID, userA, userB uuid.UUID, tokenA, tokenB string) {
	t.Helper()
	before := t271ReadMigrationState(t, f, assignmentID, userA, userB)
	sequence := "t271_abort_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	function := sequence + "_fn"
	trigger := sequence + "_trigger"
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		for _, query := range []string{
			fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON panel.product_access_assignments", trigger),
			fmt.Sprintf("DROP FUNCTION IF EXISTS panel.%s()", function),
			fmt.Sprintf("DROP SEQUENCE IF EXISTS panel.%s", sequence),
		} {
			if _, err := f.pool.Exec(f.ctx, query); err != nil {
				t.Error("cleanup T27.11 injection")
			}
		}
	}
	defer cleanup()

	f.exec(fmt.Sprintf("CREATE SEQUENCE panel.%s", sequence))
	f.exec(fmt.Sprintf(`CREATE FUNCTION panel.%s() RETURNS trigger LANGUAGE plpgsql AS $t271$
DECLARE
    seen_version bigint;
    seen_revoked boolean;
BEGIN
    IF NEW.id = '%s'::uuid AND OLD.version = 1 AND NEW.version = 2 AND NOT OLD.revoked AND NEW.revoked THEN
        SELECT version, revoked INTO seen_version, seen_revoked
        FROM panel.product_access_assignments WHERE id = NEW.id;
        IF seen_version IS DISTINCT FROM 2 OR seen_revoked IS NOT TRUE THEN
            RAISE EXCEPTION 't271 assignment update was not visible inside trigger';
        END IF;
        PERFORM nextval('panel.%s');
        RAISE EXCEPTION 't271 synthetic migration abort' USING ERRCODE = 'P0001';
    END IF;
    RETURN NEW;
END
$t271$`, function, assignmentID, sequence))
	f.exec(fmt.Sprintf(`CREATE CONSTRAINT TRIGGER %s AFTER UPDATE OF version, revoked ON panel.product_access_assignments
DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION panel.%s()`, trigger, function))

	status, _ := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
		"expectedVersion": 1,
		"productId":       productID.String(),
		"userId":          userA.String(),
		"denied":          false,
		"revoked":         true,
	}, f.origin)
	if status != http.StatusInternalServerError {
		t.Fatal("injected migration revoke did not return HTTP 500")
	}
	var reached, firstCall bool
	if err := f.pool.QueryRow(f.ctx, "SELECT is_called, last_value=1 FROM panel."+sequence).Scan(&reached, &firstCall); err != nil || !reached || !firstCall {
		t.Fatal("migration abort trigger was not reached after the assignment update")
	}

	after := t271ReadMigrationState(t, f, assignmentID, userA, userB)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("failed migration revoke changed durable state")
	}
	t27AwaitFreshSubscription(t, f)
	status, raw := rawSubscription(t, f, tokenA)
	if status != http.StatusOK {
		t.Fatal("failed migration revoke changed A subscription status")
	}
	t27AssertRawBinding(t, raw, before.UserA.XrayUUID, 443)
	status, raw = rawSubscription(t, f, tokenB)
	if status != http.StatusOK || strings.TrimSpace(raw) != "" {
		t.Fatal("failed migration revoke changed B subscription")
	}
	cleanup()
}

func t271ReadMigrationState(t *testing.T, f productAccessOperator, assignmentID, userA, userB uuid.UUID) t271MigrationState {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if status != http.StatusOK {
		t.Fatal("read migration product access state")
	}
	var fingerprint string
	userIDs := []uuid.UUID{userA, userB}
	leaseOwners := []string{userA.String(), userB.String()}
	err := f.pool.QueryRow(f.ctx, `SELECT encode(sha256(convert_to(jsonb_build_object(
        'assignment', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(a), a.xmin::text) ORDER BY a.id),'[]'::jsonb)
            FROM panel.product_access_assignments a WHERE a.id=$1),
        'users', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(u), u.xmin::text) ORDER BY u.id),'[]'::jsonb)
            FROM users u WHERE u.id=ANY($2::uuid[])),
        'traffic', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(q), q.xmin::text) ORDER BY q.user_id),'[]'::jsonb)
            FROM user_traffic q WHERE q.user_id=ANY($2::uuid[])),
        'leases', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(l), l.xmin::text) ORDER BY l.id),'[]'::jsonb)
            FROM panel.exit_leases l WHERE l.user_id=ANY($3::text[])),
        'riverJobs', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(j), j.xmin::text) ORDER BY j.id),'[]'::jsonb)
            FROM panel.river_job j),
        'audit', (SELECT COALESCE(jsonb_agg(jsonb_build_array(to_jsonb(e), e.xmin::text) ORDER BY e.id),'[]'::jsonb)
            FROM admin_audit_events e)
    )::text, 'UTF8')),'hex')`, assignmentID, userIDs, leaseOwners).Scan(&fingerprint)
	if err != nil {
		t.Fatal("read migration rollback fingerprint")
	}
	return t271MigrationState{
		DB:            fingerprint,
		ProductAccess: body,
		UserA:         t27ReadUserState(t, f, userA),
		UserB:         t27ReadUserState(t, f, userB),
	}
}
