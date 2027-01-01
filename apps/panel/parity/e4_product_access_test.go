package parity_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// TestE4ProductAccessOperatorReadWrite follows one admin action through the
// product-access API, subscriber endpoint projection and the durable River
// queue. It deliberately uses a different database guard from all older native
// stands: an accidental shared database would invalidate the effect assertions.
func TestE4ProductAccessOperatorReadWrite(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		fixture := seedProductAccessFixture(t, f)
		f.login(t)

		status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("GET product access: HTTP %d (%s)", status, responseError(body))
		}
		if len(mapObjects(productAccessRoot(body), "products")) != 0 || len(mapObjects(productAccessRoot(body), "assignments")) != 0 {
			t.Fatal("fresh product access catalog is not empty")
		}
		productID := uuid.New()
		f.cleanup(func() {
			ctx := context.Background()
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_assignments WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_bindings WHERE product_id=$1", productID)
			_, _ = f.pool.Exec(ctx, "DELETE FROM panel.product_access_products WHERE product_id=$1", productID)
		})
		beforeJobID := riverJobMaxID(t, f.pool)
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0,
			"bindingIds":      []string{fixture.bindingA.String()},
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("seed tariff bindings: HTTP %d (%s)", status, responseError(body))
		}
		if mapString(body, "status") != "queued" {
			t.Fatalf("product update must report queued status (HTTP %d)", status)
		}
		users := riverUsersSince(t, f.pool, beforeJobID)
		if len(users) != 2 || !users[fixture.userA] || !users[fixture.userB] {
			t.Fatalf("first product PUT must enqueue exactly the two prior users, got %v", users)
		}
		assertProductAccessScopes(t, f, fixture, map[uuid.UUID][]uuid.UUID{
			fixture.userA: {fixture.bindingB}, fixture.userB: {fixture.bindingB},
		})
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK {
			t.Fatalf("refresh product access: HTTP %d (%s)", status, responseError(body))
		}
		version := productAccessProductVersion(t, body, productID)

		fixture.assignmentA = uuid.New()
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+fixture.assignmentA.String(), map[string]any{
			"expectedVersion": 0,
			"productId":       productID,
			"userId":          fixture.userA.String(),
			"denied":          false,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("assign tariff to user A: HTTP %d (%s)", status, responseError(body))
		}
		assertProductAccessScopes(t, f, fixture, map[uuid.UUID][]uuid.UUID{
			fixture.userA: {fixture.bindingA, fixture.bindingB}, fixture.userB: {fixture.bindingB},
		})

		t.Run("admin_and_origin_guards", func(t *testing.T) {
			status, body := f.request(t, false, http.MethodGet, "/api/product-access", nil, f.origin)
			if status != http.StatusUnauthorized || body["error"] != "UNAUTHORIZED" {
				t.Fatalf("anonymous product access: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
				"expectedVersion": version,
				"bindingIds":      []string{fixture.bindingB.String()},
			}, "https://foreign.invalid")
			if status != http.StatusForbidden {
				t.Fatalf("foreign-origin product PUT: HTTP %d (%s)", status, responseError(body))
			}
		})

		t.Run("subscription_scope_and_binding_projection", func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				user     uuid.UUID
				wantPort int
			}{
				{name: "user_a_gets_legacy_b_and_granted_a", user: fixture.userA, wantPort: fixture.portA},
				{name: "user_b_keeps_legacy_b_only", user: fixture.userB, wantPort: fixture.portB},
			} {
				t.Run(tc.name, func(t *testing.T) {
					status, body := f.request(t, true, http.MethodGet, "/api/users/"+tc.user.String()+"/endpoints", nil, f.origin)
					if status != http.StatusOK {
						t.Fatalf("endpoint projection: HTTP %d (%s)", status, responseError(body))
					}
					if !endpointContainsPort(body, tc.wantPort) {
						t.Fatalf("subscription omitted expected port %d", tc.wantPort)
					}
					if tc.user == fixture.userA && (!endpointContainsPort(body, fixture.portA) || !endpointContainsPort(body, fixture.portB)) {
						t.Fatal("user A must have both ports 443 and 444 before the product move")
					}
					otherPort := fixture.portB
					if tc.wantPort == otherPort {
						otherPort = fixture.portA
					}
					if tc.user == fixture.userB && endpointContainsPort(body, otherPort) {
						t.Fatalf("subscription leaked port %d", otherPort)
					}
				})
			}
		})

		t.Run("retire_a_and_keep_assignment_ids", func(t *testing.T) {
			status, current := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("refresh product: HTTP %d (%s)", status, responseError(current))
			}
			productVersion := productAccessProductVersion(t, current, productID)
			status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
				"expectedVersion": productVersion,
				"bindingIds":      []string{fixture.bindingB.String()},
			}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "queued" {
				t.Fatalf("retire binding A: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userA.String()+"/endpoints", nil, f.origin)
			if status != http.StatusOK || !endpointContainsPort(body, fixture.portB) || endpointContainsPort(body, fixture.portA) {
				t.Fatalf("user A after product move must have only port %d: HTTP %d (%s)", fixture.portB, status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userB.String()+"/endpoints", nil, f.origin)
			if status != http.StatusOK || endpointContainsPort(body, fixture.portA) || endpointContainsPort(body, fixture.portB) {
				t.Fatalf("user B after product move must have no endpoints: HTTP %d (%s)", status, responseError(body))
			}
			assertProductAccessScopes(t, f, fixture, map[uuid.UUID][]uuid.UUID{
				fixture.userA: {fixture.bindingB}, fixture.userB: {},
			})
		})

		t.Run("stale_put_has_no_effects", func(t *testing.T) {
			stale := int64(1)
			jobs := riverJobMaxID(t, f.pool)
			status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+fixture.assignmentA.String(), map[string]any{
				"expectedVersion": stale - 1,
				"productId":       productID,
				"userId":          fixture.userA.String(),
				"denied":          true,
				"revoked":         false,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("stale assignment: HTTP %d, want 409 (%s)", status, responseError(body))
			}
			if riverJobMaxID(t, f.pool) != jobs {
				t.Fatal("stale assignment changed River effects")
			}
		})

		t.Run("deny_revoke_and_move_keep_stable_ids", func(t *testing.T) {
			status, current := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("refresh assignments: HTTP %d (%s)", status, responseError(current))
			}
			assignmentVersion := productAccessAssignmentVersion(t, current, fixture.assignmentA)
			status, body := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+fixture.assignmentA.String(), map[string]any{
				"expectedVersion": assignmentVersion,
				"productId":       productID,
				"userId":          fixture.userA.String(),
				"denied":          true,
				"revoked":         false,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("deny user A: HTTP %d, stable assignment id (%s)", status, responseError(body))
			}
			status, current = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("refresh revoked assignment: HTTP %d (%s)", status, responseError(current))
			}
			assignmentVersion = productAccessAssignmentVersion(t, current, fixture.assignmentA)
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+fixture.assignmentA.String(), map[string]any{
				"expectedVersion": assignmentVersion,
				"productId":       productID,
				"userId":          fixture.userA.String(),
				"denied":          false,
				"revoked":         true,
			}, f.origin)
			if status != http.StatusOK {
				t.Fatalf("revoke user A: HTTP %d, stable assignment id (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+fixture.assignmentA.String(), map[string]any{
				"expectedVersion": assignmentVersion + 1,
				"productId":       productID,
				"userId":          fixture.userA.String(),
				"denied":          false,
				"revoked":         false,
			}, f.origin)
			if status != http.StatusConflict {
				t.Fatalf("revoked assignment id was reusable: HTTP %d (%s)", status, responseError(body))
			}
		})

		t.Run("subscription_origin_owner_links_and_clear", func(t *testing.T) {
			// Both auth/status and the operator's AWG file links must use the
			// configured subscription origin, then return to the deployment origin.
			status, body := f.request(t, true, http.MethodGet, "/api/auth/status", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("auth status: HTTP %d (%s)", status, responseError(body))
			}
			panel, _ := body["panel"].(map[string]any)
			if mapString(panel, "publicUrl") != f.origin || mapString(panel, "subscriptionPathPrefix") != "/sub" {
				t.Fatal("auth status did not retain the configured panel origin and subscription prefix")
			}

			awgProfile, awgBinding, awgHost := uuid.New(), uuid.New(), uuid.New()
			f.cleanup(func() {
				f.exec("DELETE FROM amneziawg_peers WHERE profile_id=$1", awgProfile)
				f.exec("DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", fixture.group, awgProfile)
				f.exec("DELETE FROM hosts WHERE id=$1", awgHost)
				f.exec("DELETE FROM profile_node_bindings WHERE id=$1", awgBinding)
				f.exec("DELETE FROM profiles WHERE id=$1", awgProfile)
			})
			f.exec(`INSERT INTO profiles(id,name,protocol,awg_protocol,config)
				VALUES($1,'product-access-subscription','amneziawg',3,$2::jsonb)`, awgProfile,
				`{"subnet":"10.89.0.0/29","serverPublicKey":"fixture-public","obfuscation":{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":10,"h2":11,"h3":12,"h4":13}}`)
			f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,445,'udp')", awgBinding, awgProfile, fixture.node)
			f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'product-access-subscription',now())", awgHost, awgBinding)
			f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", fixture.group, awgProfile)
			f.exec("INSERT INTO amneziawg_peers(id,profile_id,user_id,ip) VALUES($1,$2,$3,'10.89.0.2'),($4,$2,$5,'10.89.0.3')", uuid.New(), awgProfile, fixture.userA, uuid.New(), fixture.userB)

			// An AWG3 peer is not ready without the node's client geometry.
			// Managed grants must not fall through to an unfiltered renderer.
			status, body = f.request(t, true, http.MethodGet, "/api/users/"+fixture.userA.String()+"/endpoints", nil, f.origin)
			if status != http.StatusServiceUnavailable || responseError(body) != "ENDPOINT_PREPARATION_REQUIRED" || body["endpoints"] != nil {
				t.Fatalf("incomplete managed AWG3 catalog: HTTP %d (%s)", status, responseError(body))
			}
			f.exec(`UPDATE nodes SET awg3_geometry='{"headerProtectionKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","mtu":1400}' WHERE id=$1`, fixture.node)
			status, _ = f.request(t, true, http.MethodPut, "/api/settings", map[string]any{"subscriptionPublicHost": "256.256.256.256"}, f.origin)
			if status != http.StatusBadRequest {
				t.Fatalf("invalid subscription host: HTTP %d", status)
			}
			const configuredHost = "subscription.example.test:8443"
			status, body = f.request(t, true, http.MethodPut, "/api/settings", map[string]any{"subscriptionPublicHost": configuredHost}, f.origin)
			if status != http.StatusOK || mapBool(body, "ok") != true {
				t.Fatalf("set subscription host: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodGet, "/api/auth/status", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("auth status after host change: HTTP %d (%s)", status, responseError(body))
			}
			panel, _ = body["panel"].(map[string]any)
			if mapString(panel, "publicUrl") != "https://"+configuredHost || mapString(panel, "subscriptionPathPrefix") != "/sub" {
				t.Fatal("subscription host change did not update the panel discovery origin")
			}
			for _, tc := range []struct {
				name, token string
				user        uuid.UUID
			}{
				{name: "user_a_exact_owner_link", token: "product-access-token-a", user: fixture.userA},
				{name: "user_b_exact_owner_link", token: "product-access-token-b", user: fixture.userB},
			} {
				t.Run(tc.name, func(t *testing.T) {
					status, body := f.request(t, true, http.MethodGet, "/api/users/"+tc.user.String()+"/endpoints", nil, f.origin)
					if status != http.StatusOK || !endpointHasSubscriptionLink(body, "https://"+configuredHost, "/sub/"+tc.token) {
						t.Fatalf("endpoint projection did not contain the configured owner link: HTTP %d", status)
					}
				})
			}

			status, body = f.request(t, true, http.MethodPut, "/api/settings", map[string]any{"subscriptionPublicHost": nil}, f.origin)
			if status != http.StatusOK || mapBool(body, "ok") != true {
				t.Fatalf("clear subscription host: HTTP %d (%s)", status, responseError(body))
			}
			status, body = f.request(t, true, http.MethodGet, "/api/auth/status", nil, f.origin)
			if status != http.StatusOK {
				t.Fatalf("auth status after clearing host: HTTP %d (%s)", status, responseError(body))
			}
			panel, _ = body["panel"].(map[string]any)
			if mapString(panel, "publicUrl") != f.origin || mapString(panel, "subscriptionPathPrefix") != "/sub" {
				t.Fatal("clearing subscription host did not restore panel origin fallback")
			}
			for _, tc := range []struct {
				name, token string
				user        uuid.UUID
			}{
				{name: "user_a_fallback_owner_link", token: "product-access-token-a", user: fixture.userA},
				{name: "user_b_fallback_owner_link", token: "product-access-token-b", user: fixture.userB},
			} {
				t.Run(tc.name, func(t *testing.T) {
					status, body := f.request(t, true, http.MethodGet, "/api/users/"+tc.user.String()+"/endpoints", nil, f.origin)
					if status != http.StatusOK || !endpointHasSubscriptionLink(body, f.origin, "/sub/"+tc.token) {
						t.Fatalf("endpoint projection did not return the panel-origin fallback: HTTP %d", status)
					}
				})
			}
		})
	})
}

type productAccessFixture struct {
	userA, userB       uuid.UUID
	bindingA, bindingB uuid.UUID
	assignmentA        uuid.UUID
	portA, portB       int
	node, group        uuid.UUID
}

func seedProductAccessFixture(t *testing.T, f productAccessOperator) productAccessFixture {
	t.Helper()
	x := productAccessFixture{userA: uuid.New(), userB: uuid.New(), bindingA: uuid.New(), bindingB: uuid.New(), portA: 443, portB: 444}
	node := uuid.New()
	x.node = node
	profileA, profileB := uuid.New(), uuid.New()
	group := uuid.New()
	x.group = group
	cleanupExec := func(query string, args ...any) {
		if _, err := f.pool.Exec(context.Background(), query, args...); err != nil {
			t.Logf("product-access cleanup query failed: %v", err)
		}
	}
	cleanup := func() {
		cleanupExec("DELETE FROM panel.product_access_assignments WHERE product_id IN (SELECT product_id FROM panel.product_access_bindings WHERE binding_id = ANY($1::uuid[]))", []uuid.UUID{x.bindingA, x.bindingB})
		cleanupExec("DELETE FROM panel.product_access_bindings WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		cleanupExec("DELETE FROM group_profiles WHERE group_id=$1", group)
		cleanupExec("DELETE FROM group_members WHERE group_id=$1", group)
		cleanupExec("DELETE FROM groups WHERE id=$1", group)
		cleanupExec("DELETE FROM hosts WHERE binding_id = ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		cleanupExec("DELETE FROM profile_node_bindings WHERE id = ANY($1::uuid[])", []uuid.UUID{x.bindingA, x.bindingB})
		cleanupExec("DELETE FROM profiles WHERE id = ANY($1::uuid[])", []uuid.UUID{profileA, profileB})
		cleanupExec("DELETE FROM users WHERE id = ANY($1::uuid[])", []uuid.UUID{x.userA, x.userB})
		cleanupExec("DELETE FROM nodes WHERE id=$1", node)
	}
	f.cleanup(cleanup)
	f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'product-access-node','127.0.0.1:1','online',decode('00','hex'),now(),now())`, node)
	f.exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,$3,'active',$4,'fixture-hy','fixture-wg-private','fixture-wg-public','fixture-naive',$1,now()),
		       ($5,$6,$7,'active',$8,'fixture-hy','fixture-wg-private','fixture-wg-public','fixture-naive',$5,now())`,
		x.userA, "paccess-a", "product-access-a", "product-access-token-a", x.userB, "paccess-b", "product-access-b", "product-access-token-b")
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'product-access-squad',now())", group)
	f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2),($1,$3)", group, x.userA, x.userB)
	for _, p := range []struct {
		profile, binding uuid.UUID
		name             string
		port             int
	}{
		{profileA, x.bindingA, "product-access-a", 443},
		{profileB, x.bindingB, "product-access-b", 444},
	} {
		f.exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray',$3::jsonb)", p.profile, p.name, `{"subprotocol":"vless","securityLayer":"none"}`)
		f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'tcp')", p.binding, p.profile, node, p.port)
		host := uuid.New()
		f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,$3,now())", host, p.binding, p.name)
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, p.profile)
	}
	return x
}

type productAccessOperator struct {
	abPanel      *abPanelRuntime
	lookupCLI    *portLookupLifecycle
	advanceCache func(time.Duration)
	redisURL     string
	origin       string
	ctx          context.Context
	pool         *pgxpool.Pool
	admin        uuid.UUID
	client       *http.Client
	anon         *http.Client
	sub          settings.Sub
	cleanup      func(func())
	exec         func(string, ...any)
}

func withProductAccessOperator(t *testing.T, run func(productAccessOperator)) {
	withProductAccessOperatorOptions(t, nil, run)
}

type productAccessOperatorOptions struct {
	restartAB    bool
	awgScheduler bool
	snapshot     settings.SnapshotListener
	sub          settings.Sub
}

func withProductAccessOperatorOptions(t *testing.T, options *productAccessOperatorOptions, run func(productAccessOperator)) {
	dsn := os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL for iceslab_product_access_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_product_access_test" || u.RawQuery != "" {
		t.Fatal("product-access fixture requires a dedicated 127.0.0.1/iceslab_product_access_test URL without query")
	}
	budget := 75 * time.Second
	if os.Getenv("ICESLAB_NO_ADS_QUEUE_DIR") != "" {
		// The opt-in queue rehearsal waits for the production one-minute snooze.
		budget += 90 * time.Second
	}
	if options != nil && options.awgScheduler {
		budget = 140 * time.Second
		if os.Getenv("ICESLAB_E4_AWG_GENERATION") == "lease" && os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" {
			budget = 235 * time.Second
		}
	}
	ctx, stop := context.WithTimeout(t.Context(), budget)
	defer stop()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil || poolConfig.ConnConfig.Host != "127.0.0.1" || poolConfig.ConnConfig.Database != "iceslab_product_access_test" {
		t.Fatal("invalid product-access test database configuration")
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database() = 'iceslab_product_access_test'
		AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace = 'public'::regnamespace)`).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing to migrate a nonempty or foreign product-access database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "db", "migrations")), log); err != nil {
		t.Fatal("bootstrap product-access stand: ", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	admin := uuid.New()
	exec("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", admin, "paccess-"+admin.String())
	defer func() {
		_, _ = pool.Exec(ctx, "DELETE FROM api_tokens WHERE created_by_admin_id=$1", admin)
		_, _ = pool.Exec(ctx, "DELETE FROM admin_users WHERE id=$1", admin)
	}()
	cache := miniredis.RunT(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	origin := "http://" + addr
	env := map[string]string{
		"ICESLAB_STAND_LISTEN": addr, "ICESLAB_STAND_DATABASE_URL": dsn,
		"ICESLAB_STAND_REDIS_URL": "redis://" + cache.Addr(), "ICESLAB_STAND_JWT_SECRET": uuid.NewString(),
		"ICESLAB_STAND_PUBLIC_URL": origin, "ICESLAB_STAND_NODE_ENV": "test",
	}
	if options != nil && options.snapshot.Listen != "" {
		env["ICESLAB_STAND_API_SNAPSHOT_LISTEN"] = options.snapshot.Listen
		env["ICESLAB_STAND_API_SNAPSHOT_TLS_CERT"] = options.snapshot.CertFile
		env["ICESLAB_STAND_API_SNAPSHOT_TLS_KEY"] = options.snapshot.KeyFile
		env["ICESLAB_STAND_API_SNAPSHOT_CLIENT_CA"] = options.snapshot.ClientCAFile
		env["ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC"] = "1"
		env["ICESLAB_STAND_HWID_MAX_DEVICES_PER_USER"] = "1000"
	}
	cfg, err := settings.APIStandFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal("invalid product-access stand config: ", err)
	}
	runner, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	defer cancel()
	var panel *abPanelRuntime
	if options != nil && options.restartAB {
		panel = newABPanel(t, env, options.sub)
		defer panel.stop(t)
		panel.start(t, ctx, &panel.api)
		panel.start(t, ctx, &panel.sub)
	} else {
		go func() { done <- app.RunAPIStand(runner, cfg, settings.Notifications{}, "product-access-test", log) }()
	}
	client, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Jar: client, Timeout: 4 * time.Second}
	noCookieClient := &http.Client{Timeout: 4 * time.Second}
	ready := func() bool {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/-/live", nil)
		resp, e := httpClient.Do(req)
		if e != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("product-access stand did not start")
		case <-time.After(50 * time.Millisecond):
		}
	}
	var clean []func()
	defer func() {
		for i := len(clean) - 1; i >= 0; i-- {
			clean[i]()
		}
		cancel()
		if panel != nil {
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("product-access stand did not stop")
		}
	}()
	operator := productAccessOperator{abPanel: panel, advanceCache: cache.FastForward, redisURL: env["ICESLAB_STAND_REDIS_URL"], origin: origin, ctx: ctx, pool: pool, admin: admin, client: httpClient, anon: noCookieClient, cleanup: func(fn func()) { clean = append(clean, fn) }, exec: exec}
	if options != nil {
		operator.sub = options.sub
	}
	run(operator)
}

func (f productAccessOperator) login(t *testing.T) bool {
	t.Helper()
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE admin_users SET password_hash=$1 WHERE id=$2", string(hash), f.admin)
	payload := map[string]string{"username": "paccess-" + f.admin.String(), "password": password}
	status, body := f.request(t, true, http.MethodPost, "/api/auth/login", payload, f.origin)
	if status != http.StatusOK {
		t.Fatalf("admin login: HTTP %d (%s)", status, responseError(body))
	}
	return true
}

func (f productAccessOperator) request(t *testing.T, session bool, method, path string, body any, origin string, token ...string) (int, map[string]any) {
	t.Helper()
	var raw io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = strings.NewReader(string(encoded))
	}
	req, err := http.NewRequestWithContext(f.ctx, method, f.origin+path, raw)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if len(token) > 0 {
		req.Header.Set("Authorization", "Bearer "+token[0])
	}
	client := f.client
	if !session {
		client = f.anon
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var result map[string]any
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result); err != nil && res.StatusCode != http.StatusNoContent {
		t.Fatalf("decode %s %s response: %v", method, path, err)
	}
	return res.StatusCode, result
}

func productAccessProductVersion(t *testing.T, body map[string]any, product uuid.UUID) int64 {
	t.Helper()
	for _, row := range mapObjects(productAccessRoot(body), "products") {
		if mapString(row, "id") == product.String() {
			return mapInt64(row, "version")
		}
	}
	t.Fatalf("product %s missing from product-access snapshot", product)
	return 0
}

func productAccessAssignmentVersion(t *testing.T, body map[string]any, id uuid.UUID) int64 {
	t.Helper()
	for _, row := range mapObjects(productAccessRoot(body), "assignments") {
		if mapString(row, "id") == id.String() {
			return mapInt64(row, "version")
		}
	}
	t.Fatalf("assignment %s missing from product-access snapshot", id)
	return 0
}

func productAccessRoot(body map[string]any) map[string]any {
	if nested, ok := body["data"].(map[string]any); ok {
		return nested
	}
	return body
}

func mapObjects(root map[string]any, key string) []map[string]any {
	rows, _ := root[key].([]any)
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if object, ok := row.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}

func mapString(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

func mapBool(object map[string]any, key string) bool {
	value, _ := object[key].(bool)
	return value
}

func mapInt64(object map[string]any, key string) int64 {
	switch value := object[key].(type) {
	case float64:
		return int64(value)
	case json.Number:
		n, _ := value.Int64()
		return n
	case string:
		var n int64
		_, _ = fmt.Sscan(value, &n)
		return n
	default:
		return 0
	}
}

func assertProductAccessScopes(t *testing.T, f productAccessOperator, fixture productAccessFixture, want map[uuid.UUID][]uuid.UUID) {
	t.Helper()
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin product-access scope snapshot")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	at := time.Now().UTC()
	admissions, err := subscribers.NodeAdmissionsInTx(f.ctx, tx, fixture.node, at)
	if err != nil {
		t.Fatal("read desired node admissions")
	}
	roster, err := subscribers.InboundRoster(f.ctx, tx, fixture.node, at)
	if err != nil {
		t.Fatal("read full inbound roster")
	}
	for user, expected := range want {
		target, err := subscribers.DesiredNodeMembership(f.ctx, tx, user, fixture.node, at)
		if err != nil || target == nil {
			t.Fatalf("missing desired membership for synthetic user")
		}
		got := []string{}
		if target.Add != nil && target.Add.InboundIDs != nil {
			got = append(got, *target.Add.InboundIDs...)
		}
		if !sameUUIDStrings(got, expected) {
			t.Fatalf("desired membership scope mismatch for synthetic user: action=%s got=%v want=%v", target.Action, got, expected)
		}
		var admission *subscribers.NodeAdmission
		for i := range admissions {
			if admissions[i].UserID == user {
				admission = &admissions[i]
				break
			}
		}
		if admission == nil || !sameUUIDs(admission.InboundIDs, expected) {
			t.Fatalf("node admission scope mismatch for synthetic user")
		}
		var entry *subscribers.InboundRosterEntry
		for i := range roster {
			if roster[i].Request.UserID == user.String() {
				entry = &roster[i]
				break
			}
		}
		if entry == nil || entry.Request.InboundIDs == nil || !sameUUIDStrings(*entry.Request.InboundIDs, expected) {
			t.Fatalf("full roster scope mismatch for synthetic user")
		}
	}
}

func sameUUIDs(got, want []uuid.UUID) bool {
	actual := make([]string, len(got))
	for i, id := range got {
		actual[i] = id.String()
	}
	return sameUUIDStrings(actual, want)
}

func sameUUIDStrings(got []string, want []uuid.UUID) bool {
	expected := make([]string, len(want))
	for i, id := range want {
		expected[i] = id.String()
	}
	slices.Sort(got)
	slices.Sort(expected)
	return slices.Equal(got, expected)
}

func endpointContainsPort(body map[string]any, port int) bool {
	rows, _ := body["endpoints"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if mapInt64(row, "port") == int64(port) {
			return true
		}
	}
	return false
}

func endpointHasSubscriptionLink(body map[string]any, origin, path string) bool {
	base, err := url.Parse(origin)
	if err != nil {
		return false
	}
	rows, _ := body["endpoints"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		uri, _ := row["uri"].(string)
		parsed, err := url.Parse(uri)
		if err == nil && parsed.Scheme == base.Scheme && parsed.Host == base.Host && parsed.Path == path &&
			parsed.User == nil && parsed.Fragment == "" && parsed.Query().Get("format") == "wgconf" &&
			parsed.Query().Get("node") != "" && row["protocol"] == "amneziawg" {
			return true
		}
	}
	return false
}

func responseError(body map[string]any) string {
	if code := mapString(body, "error"); code != "" {
		return code
	}
	return "no error code"
}

func riverJobMaxID(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "SELECT coalesce(max(id),0) FROM panel.river_job").Scan(&id); err != nil {
		t.Fatal(fmt.Errorf("read River job watermark: %w", err))
	}
	return id
}

func riverUsersSince(t *testing.T, pool *pgxpool.Pool, watermark int64) map[uuid.UUID]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), "SELECT DISTINCT args->>'userId' FROM panel.river_job WHERE id>$1 AND args ? 'userId'", watermark)
	if err != nil {
		t.Fatal(fmt.Errorf("read River user effects: %w", err))
	}
	defer rows.Close()
	users := make(map[uuid.UUID]bool)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		id, err := uuid.Parse(raw)
		if err != nil {
			t.Fatalf("River effect has invalid user id %q", raw)
		}
		users[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return users
}
