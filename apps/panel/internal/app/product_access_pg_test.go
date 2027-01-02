package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func TestProductAccessRollbackAndPrivateLeasePostgres(t *testing.T) {
	const dbName = "iceslab_product_access_rollback_test"
	const origin = "https://fixture.invalid"
	dsn := os.Getenv("ICESLAB_PRODUCT_ACCESS_ROLLBACK_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_PRODUCT_ACCESS_ROLLBACK_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+dbName || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		t.Fatal("expected a dedicated loopback product access rollback database URL without options")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open product access fixture database")
	}
	defer pool.Close()
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND to_regnamespace('panel') IS NULL AND NOT EXISTS
		(SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, dbName).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("requires a fresh, dedicated loopback database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), nil); err != nil {
		t.Fatalf("bootstrap product access rollback fixture: %v", err)
	}

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("seed product access fixture: %v", err)
		}
	}
	admin, user, node, profile, binding := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	product, assignment := uuid.New(), uuid.New()
	exec(`INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,'product-fixture','fixture',now())`, admin)
	exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at,hwid_device_limit)
		VALUES($1,$2,'product-fixture',$3,'test','test','test','test',$1,'["xray"]',now(),1)`, user, user.String()[:8], uuid.NewString())
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'product-node','192.0.2.59','online','fixture',now())`, node)
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'product-profile','xray','{"subprotocol":"vless","security":"none"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport) VALUES($1,$2,$3,443,'tcp')`, binding, node, profile)
	logger := slog.New(slog.DiscardHandler)
	writers, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	refreshes := 0
	parts := Parts{Logger: logger, Auth: releaseAccessVerifier{p: kernel.Principal{AdminID: admin.String(), AdminLabel: "product-fixture", Role: "admin"}}, refreshSubscriptions: func() { refreshes++ }}
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	mux := http.NewServeMux()
	registerProductAccess(humago.New(mux, apiConfig("test")), parts, pool, writers, origin, kernel.FixedClock(now))
	call := func(method, path, body string, want int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: "fixture"})
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, req)
		if reply.Code != want || reply.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s: status %d, cache %q, want %d private no-store", method, reply.Code, reply.Header().Get("Cache-Control"), want)
		}
		return reply.Body.String()
	}

	// Sequence advancement survives transaction rollback. It proves the injected
	// failure occurred at the real River insert, not during an earlier check.
	exec(`CREATE SEQUENCE panel.product_access_queue_attempt`)
	exec(`ALTER TABLE panel.river_job ADD CONSTRAINT product_access_refuse_sync
		CHECK (kind <> 'apply_node_inbounds' OR nextval('panel.product_access_queue_attempt') = 0) NOT VALID`)
	path := "/api/product-access/products/" + product.String()
	body := fmt.Sprintf(`{"expectedVersion":0,"bindingIds":["%s"]}`, binding)
	var revision int64
	if err := pool.QueryRow(ctx, "SELECT desired_revision FROM nodes WHERE id=$1", node).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	failed := call(http.MethodPut, path, body, 500)
	var clean bool
	err = pool.QueryRow(ctx, `SELECT (SELECT is_called FROM panel.product_access_queue_attempt)
		AND NOT EXISTS (SELECT FROM panel.product_access_products)
		AND NOT EXISTS (SELECT FROM panel.product_access_bindings)
		AND NOT EXISTS (SELECT FROM admin_audit_events WHERE target_id=$1)
		AND NOT EXISTS (SELECT FROM panel.river_job WHERE kind='apply_node_inbounds')
		AND (SELECT desired_revision=$2 FROM nodes WHERE id=$3)`, product, revision, node).Scan(&clean)
	if err != nil || !clean || refreshes != 0 || strings.Contains(failed, "product_access_refuse_sync") {
		t.Fatalf("River failure did not roll back cleanly: %v", err)
	}
	exec(`ALTER TABLE panel.river_job DROP CONSTRAINT product_access_refuse_sync`)
	queued := call(http.MethodPut, path, body, 200)
	var result productAccessResult
	if json.Unmarshal([]byte(queued), &result) != nil || result.Version != 1 || result.Status != "queued" || refreshes != 1 {
		t.Fatal("successful commit did not queue and refresh version 1")
	}
	var audited bool
	err = pool.QueryRow(ctx, `SELECT count(*)=1 FROM admin_audit_events WHERE target_id=$1 AND actor_id=$2
		AND action='settings.update' AND outcome='ok' AND detail='{"changed":["productAccess.products"]}'::jsonb`, product, admin).Scan(&audited)
	if err != nil || !audited {
		t.Fatalf("expected a single redacted product audit: %v", err)
	}

	store := exitrights.NewStore(pool)
	lease := productFixtureLease(t, store, product, user, node, now)
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,user_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,$5,$6)`, assignment, product, user, lease.ID, int64(lease.Version), lease.ExpiresAt)
	check := func(want bool) {
		t.Helper()
		raw := call(http.MethodGet, "/api/product-access", "", 200)
		var view productAccessView
		if json.Unmarshal([]byte(raw), &view) != nil || len(view.Assignments) != 1 || view.Assignments[0].ID != assignment ||
			view.Assignments[0].LeaseVerified == nil || *view.Assignments[0].LeaseVerified != want {
			t.Fatalf("private lease verified: want %t", want)
		}
		for _, marker := range []string{lease.ID, lease.PublicIP, lease.OperationKey, lease.CandidateID, "leaseVersion", "expiresAt"} {
			if strings.Contains(raw, marker) {
				t.Fatal("private lease material in operator projection")
			}
		}
	}
	check(true)
	edit := fmt.Sprintf(`{"expectedVersion":1,"productId":"%s","userId":"%s","denied":false,"revoked":false}`, product, user)
	call(http.MethodPut, "/api/product-access/assignments/"+assignment.String(), edit, 409)
	call(http.MethodPut, "/api/product-access/assignments/"+uuid.NewString(), strings.Replace(edit, "Version\":1", "Version\":0", 1), 409)
	if refreshes != 1 {
		t.Fatal("private conversion refreshed subscriber access")
	}
	check(true)
	if _, err := store.Revoke(ctx, exitrights.LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func productFixtureLease(t *testing.T, store *exitrights.Store, product, user, node uuid.UUID, now time.Time) exitrights.Lease {
	t.Helper()
	ctx := t.Context()
	lease, err := store.Reserve(ctx, exitrights.LeaseRequest{
		OperationKey: "product-private-receipt", Now: now, TTL: time.Minute, Quarantine: time.Minute,
		Request: exitrights.Request{UserID: user.String(), PoolID: "private-pool", Product: product.String(), Protocol: "vless",
			ACL: exitrights.ACL{PersonalProducts: map[string]bool{product.String(): true}, PersonalIDs: map[string]bool{"private-candidate": true}}},
		Candidate: exitrights.Candidate{ID: "private-candidate", PoolID: "private-pool", NodeID: node.String(), OwnerID: user.String(),
			PublicIP: "1.2.3.4", Scope: exitrights.ScopePersonal, Healthy: true, Confirmed: true, State: exitrights.AddressConfirmed, Weight: 1, Capacity: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []exitrights.LeaseSide{exitrights.LeaseSideEntry, exitrights.LeaseSideExit} {
		lease, err = store.Apply(ctx, exitrights.ApplyReceipt{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP, Side: side}, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	lease, err = store.ConfirmExternalIP(ctx, exitrights.ExternalIPProof{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version, PublicIP: lease.PublicIP})
	if err != nil {
		t.Fatal(err)
	}
	lease, err = store.Activate(ctx, exitrights.LeaseAction{LeaseID: lease.ID, OperationKey: lease.OperationKey, Version: lease.Version}, now)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}
