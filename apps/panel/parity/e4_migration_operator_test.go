package parity_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/migrationpreview"
	"github.com/jackc/pgx/v5"
)

// TestE4MigrationOperatorPostgres covers the deliberately narrow operator
// path used by the migration rehearsal: create one subscriber through the
// users API, grant one product binding, and compare the same synthetic account
// with the offline migration preview. It is not a full migration test.
func TestE4MigrationOperatorPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		const gib = int64(1 << 30)
		f.login(t)

		node, profileA, profileB := uuid.New(), uuid.New(), uuid.New()
		bindingA, bindingB := uuid.New(), uuid.New()
		hostA, hostB := uuid.New(), uuid.New()
		group := uuid.New()
		productID, assignmentID := uuid.New(), uuid.New()
		userA, userB := uuid.Nil, uuid.Nil
		f.cleanup(func() {
			ctx := context.Background()
			for _, query := range []string{
				"DELETE FROM panel.product_access_assignments WHERE product_id=$1",
				"DELETE FROM panel.product_access_bindings WHERE product_id=$1",
				"DELETE FROM panel.product_access_products WHERE product_id=$1",
				"DELETE FROM group_profiles WHERE group_id=$1",
				"DELETE FROM group_members WHERE group_id=$1",
				"DELETE FROM groups WHERE id=$1",
				"DELETE FROM hosts WHERE id = ANY($1::uuid[])",
				"DELETE FROM profile_node_bindings WHERE id = ANY($1::uuid[])",
				"DELETE FROM profiles WHERE id = ANY($1::uuid[])",
				"DELETE FROM users WHERE id = ANY($1::uuid[])",
				"DELETE FROM nodes WHERE id=$1",
			} {
				var args []any
				switch query {
				case "DELETE FROM panel.product_access_assignments WHERE product_id=$1", "DELETE FROM panel.product_access_bindings WHERE product_id=$1", "DELETE FROM panel.product_access_products WHERE product_id=$1":
					args = []any{productID}
				case "DELETE FROM group_profiles WHERE group_id=$1", "DELETE FROM group_members WHERE group_id=$1", "DELETE FROM groups WHERE id=$1":
					args = []any{group}
				case "DELETE FROM hosts WHERE id = ANY($1::uuid[])":
					args = []any{[]uuid.UUID{hostA, hostB}}
				case "DELETE FROM profile_node_bindings WHERE id = ANY($1::uuid[])":
					args = []any{[]uuid.UUID{bindingA, bindingB}}
				case "DELETE FROM profiles WHERE id = ANY($1::uuid[])":
					args = []any{[]uuid.UUID{profileA, profileB}}
				case "DELETE FROM users WHERE id = ANY($1::uuid[])":
					ids := make([]uuid.UUID, 0, 2)
					if userA != uuid.Nil {
						ids = append(ids, userA)
					}
					if userB != uuid.Nil {
						ids = append(ids, userB)
					}
					args = []any{ids}
				case "DELETE FROM nodes WHERE id=$1":
					args = []any{node}
				}
				if _, err := f.pool.Exec(ctx, query, args...); err != nil {
					t.Log("migration fixture cleanup failed")
				}
			}
		})

		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
			VALUES($1,$2,'127.0.0.1','online',decode('00','hex'),now(),now())`, node, "t27-migration-"+node.String())
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", group, "t27-migration-"+group.String())
		for _, item := range []struct {
			profile, binding, host uuid.UUID
			name                   string
			port                   int
		}{
			{profileA, bindingA, hostA, "t27-migration-a", 443},
			{profileB, bindingB, hostB, "t27-migration-b", 444},
		} {
			f.exec(`INSERT INTO profiles(id,name,protocol,config)
				VALUES($1,$2,'xray',$3::jsonb)`, item.profile, item.name, `{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`)
			f.exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
				VALUES($1,$2,$3,$4,'tcp')`, item.binding, item.profile, node, item.port)
			f.exec(`INSERT INTO hosts(id,binding_id,remark,security_layer,updated_at)
				VALUES($1,$2,$3,'none',now())`, item.host, item.binding, item.name)
		}
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profileA)
		var allBindings int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM group_profiles
			WHERE group_id='00000000-0000-0000-0000-000000000001'::uuid
			AND profile_id = ANY($1::uuid[])`, []uuid.UUID{profileA, profileB}).Scan(&allBindings); err != nil {
			t.Fatal("check system All profile grants")
		}
		if allBindings != 0 {
			t.Fatal("synthetic profiles unexpectedly inherited the system All grant")
		}

		oldExpiry := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Second)
		newExpiry := oldExpiry.Add(24 * time.Hour)
		payloadA := map[string]any{
			"username":             "t27-migration-a-" + uuid.NewString(),
			"sourceId":             "t27-source-a-" + uuid.NewString(),
			"subscriptionToken":    "t27-token-a-" + uuid.NewString(),
			"vlessUuid":            uuid.NewString(),
			"expireAt":             oldExpiry.Format(time.RFC3339),
			"trafficLimitGb":       3,
			"trafficLimitStrategy": "no_reset",
			"enabledProtocols":     []string{"xray"},
		}
		externalID := payloadA["sourceId"].(string)
		payloadB := map[string]any{
			"username":             "t27-migration-b-" + uuid.NewString(),
			"sourceId":             "t27-source-b-" + uuid.NewString(),
			"subscriptionToken":    "t27-token-b-" + uuid.NewString(),
			"vlessUuid":            uuid.NewString(),
			"expireAt":             oldExpiry.Format(time.RFC3339),
			"trafficLimitGb":       7,
			"trafficLimitStrategy": "no_reset",
			"enabledProtocols":     []string{"xray"},
		}

		// Deliberately do not retain the first response: the next request models
		// a client retry after losing the response on the wire.
		status, _ := f.request(t, true, http.MethodPost, "/api/users", payloadA, f.origin)
		if status != http.StatusCreated {
			t.Fatalf("create imported user A: HTTP %d", status)
		}
		userA = t27FindUser(t, f, payloadA["username"].(string))
		f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, userA)
		beforeA := t27ReadUserState(t, f, userA)
		if beforeA.SourceID != payloadA["sourceId"].(string) {
			t.Fatal("user A did not retain sourceId")
		}
		if !beforeA.ExpireAt.UTC().Equal(oldExpiry) {
			t.Fatal("user A did not retain the paid term")
		}
		if beforeA.TrafficLimitBytes != 3*gib {
			t.Fatal("user A did not retain the exact GiB quota")
		}
		if beforeA.XrayUUID == uuid.Nil || beforeA.XrayUUID == userA {
			t.Fatal("synthetic user A did not keep a distinct xray_uuid")
		}
		t27AssertUserAPI(t, f, userA, oldExpiry, 3*gib)

		status, body := f.request(t, true, http.MethodPost, "/api/users", payloadA, f.origin)
		if status != http.StatusConflict || responseError(body) != "USERNAME_TAKEN" {
			t.Fatalf("lost-response retry: HTTP %d (%s)", status, responseError(body))
		}
		second := make(map[string]any, len(payloadA))
		for key, value := range payloadA {
			second[key] = value
		}
		second["username"] = "t27-migration-retry-" + uuid.NewString()
		second["subscriptionToken"] = "t27-token-source-collision-" + uuid.NewString()
		status, body = f.request(t, true, http.MethodPost, "/api/users", second, f.origin)
		if status != http.StatusConflict || responseError(body) != "SOURCE_ID_TAKEN" {
			t.Fatalf("source-id retry: HTTP %d (%s)", status, responseError(body))
		}
		var count int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM users WHERE source_id=$1", payloadA["sourceId"].(string)).Scan(&count); err != nil || count != 1 {
			t.Fatal("lost-response retry created a second source record")
		}
		afterRetry := t27ReadUserState(t, f, userA)
		if !reflect.DeepEqual(beforeA, afterRetry) {
			t.Fatal("lost-response retry extended or changed user A")
		}

		status, _ = f.request(t, true, http.MethodPost, "/api/users", payloadB, f.origin)
		if status != http.StatusCreated {
			t.Fatalf("create control user B: HTTP %d", status)
		}
		userB = t27FindUser(t, f, payloadB["username"].(string))
		beforeB := t27ReadUserState(t, f, userB)
		beforeBAPI := t27PublicUser(t, f, userB)
		t27AssertNarrowGroup(t, f, group, userA, userB, profileA, profileB)

		initial := t27MigrationAccount(externalID, oldExpiry, 3*gib, []string{"binding-a"})
		firstPreview := t27Preview(t, nil, initial)
		if firstPreview.Created != 1 || firstPreview.Changed != 0 || firstPreview.Blocked != 0 || len(firstPreview.Rows) != 1 || firstPreview.Rows[0].Action != "create" {
			t.Fatal("migration preview did not accept the narrow synthetic creation")
		}

		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userA.String(), map[string]any{"expireAt": newExpiry.Format(time.RFC3339)}, f.origin)
		if status != http.StatusOK {
			t.Fatalf("explicit paid-term update: HTTP %d (%s)", status, responseError(body))
		}
		if !t27ParseExpiry(t, mapString(body, "expireAt")).Equal(newExpiry) {
			t.Fatal("explicit paid-term response returned the wrong expiry")
		}
		if mapInt64(body, "trafficLimitBytes") != 3*gib {
			t.Fatal("explicit paid-term response changed the exact GiB quota")
		}
		if mapInt64(body, "trafficUsedBytes") != 0 {
			t.Fatal("explicit paid-term response reported nonzero usage")
		}
		updatedA := t27ReadUserState(t, f, userA)
		if updatedA.TrafficLimitBytes != 3*gib {
			t.Fatal("explicit paid-term update changed the exact GiB quota")
		}
		if !updatedA.ExpireAt.UTC().Equal(newExpiry) {
			t.Fatal("explicit paid-term update was not durable")
		}
		secondPreview := t27Preview(t, initial, t27MigrationAccount(externalID, newExpiry, 3*gib, []string{"binding-a"}))
		if secondPreview.Created != 0 || secondPreview.Changed != 1 || secondPreview.Blocked != 0 || len(secondPreview.Rows) != 1 || secondPreview.Rows[0].Action != "update" || !slices.Equal(secondPreview.Rows[0].Fields, []string{"paidUntil"}) {
			t.Fatal("migration preview did not report only the explicit paid-term delta")
		}

		status, body = f.request(t, true, http.MethodPut, "/api/product-access/products/"+productID.String(), map[string]any{
			"expectedVersion": 0,
			"bindingIds":      []string{bindingA.String()},
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("grant product binding A: HTTP %d (%s)", status, responseError(body))
		}
		t27AssertNoEndpointPorts(t, f, userA)
		t27AssertNoEndpointPorts(t, f, userB)
		beforeAssignmentA := awaitRawSubscription(t, f, payloadA["subscriptionToken"].(string), func(raw string) bool { return strings.TrimSpace(raw) == "" })
		t27AssertEmptyRaw(t, beforeAssignmentA)
		beforeAssignmentB := awaitRawSubscription(t, f, payloadB["subscriptionToken"].(string), func(raw string) bool { return strings.TrimSpace(raw) == "" })
		t27AssertEmptyRaw(t, beforeAssignmentB)
		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 0,
			"productId":       productID.String(),
			"userId":          userA.String(),
			"denied":          false,
			"revoked":         false,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("assign product to user A: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
		if status != http.StatusOK || len(mapObjects(productAccessRoot(body), "products")) != 1 || len(mapObjects(productAccessRoot(body), "assignments")) != 1 {
			t.Fatal("product-access API did not retain exactly one narrow grant")
		}
		assertProductAccessScopes(t, f, productAccessFixture{userA: userA, userB: userB, bindingA: bindingA, bindingB: bindingB, node: node}, map[uuid.UUID][]uuid.UUID{
			userA: {bindingA},
		})
		t27AssertNoProductAccess(t, f, userB, node)

		t27AssertEndpointBindingA(t, f, userA)
		t27AssertNoEndpointPorts(t, f, userB)
		rawA := awaitRawSubscription(t, f, payloadA["subscriptionToken"].(string), func(raw string) bool { return rawHasVLESSPort(raw, "443") })
		t27AssertRawBinding(t, rawA, beforeA.XrayUUID, 443)
		rawB := awaitRawSubscription(t, f, payloadB["subscriptionToken"].(string), func(raw string) bool { return !rawHasVLESSPort(raw, "443") })
		t27AssertEmptyRaw(t, rawB)
		t271AssertMigrationAbort(t, f, productID, assignmentID, userA, userB, payloadA["subscriptionToken"].(string), payloadB["subscriptionToken"].(string))

		status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignmentID.String(), map[string]any{
			"expectedVersion": 1,
			"productId":       productID.String(),
			"userId":          userA.String(),
			"denied":          false,
			"revoked":         true,
		}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "queued" {
			t.Fatalf("revoke product assignment: HTTP %d (%s)", status, responseError(body))
		}
		t27AssertRevokedAssignment(t, f, assignmentID)
		t27AssertNoEndpointPorts(t, f, userA)
		t27AssertNoEndpointPorts(t, f, userB)
		afterRevokeA := awaitRawSubscription(t, f, payloadA["subscriptionToken"].(string), func(raw string) bool { return strings.TrimSpace(raw) == "" })
		t27AssertEmptyRaw(t, afterRevokeA)
		afterRevokeB := awaitRawSubscription(t, f, payloadB["subscriptionToken"].(string), func(raw string) bool { return strings.TrimSpace(raw) == "" })
		t27AssertEmptyRaw(t, afterRevokeB)
		t27AssertNarrowGroup(t, f, group, userA, userB, profileA, profileB)
		t27AssertMembershipRemove(t, f, userA, node)

		afterB := t27ReadUserState(t, f, userB)
		afterBAPI := t27PublicUser(t, f, userB)
		if !reflect.DeepEqual(beforeB, afterB) || !reflect.DeepEqual(beforeBAPI, afterBAPI) {
			t.Fatal("product grant or term update changed the control user")
		}
	})
}

func t27AssertEndpointBindingA(t *testing.T, f productAccessOperator, user uuid.UUID) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, f.origin)
	if status != http.StatusOK || !endpointContainsPort(body, 443) || endpointContainsPort(body, 444) {
		t.Fatal("user A endpoint API did not expose only binding A")
	}
}

func t27AssertNoEndpointPorts(t *testing.T, f productAccessOperator, user uuid.UUID) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, f.origin)
	if status != http.StatusOK {
		t.Fatal("user endpoint API failed")
	}
	if endpointContainsPort(body, 443) || endpointContainsPort(body, 444) {
		t.Fatal("user received a product binding outside the active assignment")
	}
}

func t27AssertEmptyRaw(t *testing.T, raw string) {
	t.Helper()
	if strings.TrimSpace(raw) != "" {
		t.Fatal("raw subscription contains an unexpected configuration")
	}
}

func t27AssertRevokedAssignment(t *testing.T, f productAccessOperator, assignment uuid.UUID) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/product-access", nil, f.origin)
	if status != http.StatusOK {
		t.Fatal("read revoked product assignment")
	}
	if productAccessAssignmentVersion(t, body, assignment) != 2 {
		t.Fatal("revoked product assignment did not advance to version 2")
	}
	for _, row := range mapObjects(productAccessRoot(body), "assignments") {
		if mapString(row, "id") == assignment.String() {
			if !mapBool(row, "revoked") || mapBool(row, "denied") {
				t.Fatal("product assignment has the wrong revoked status")
			}
			return
		}
	}
	t.Fatal("revoked product assignment is missing")
}

func t27AssertMembershipRemove(t *testing.T, f productAccessOperator, user, node uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin membership removal snapshot")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	target, err := subscribers.DesiredNodeMembership(f.ctx, tx, user, node, time.Now().UTC())
	if err != nil {
		t.Fatal("read membership removal target")
	}
	if target == nil {
		t.Fatal("missing membership removal target")
	}
	if target.NodeID != node {
		t.Fatal("membership removal target points to another node")
	}
	if target.Action != subscribers.MembershipRemove {
		t.Fatal("membership target was not converted to remove")
	}
	if target.Add != nil || target.CascadeAdd != nil {
		t.Fatal("membership removal target contains an add scope")
	}
}

func t27AssertNarrowGroup(t *testing.T, f productAccessOperator, group, userA, userB, profileA, profileB uuid.UUID) {
	t.Helper()
	checks := []struct {
		query string
		want  int
		args  []any
		msg   string
	}{
		{"SELECT count(*) FROM group_members WHERE group_id=$1 AND user_id=$2", 1, []any{group, userA}, "A is not in the synthetic squad"},
		{"SELECT count(*) FROM group_members WHERE group_id=$1 AND user_id=$2", 0, []any{group, userB}, "B is in the synthetic squad"},
		{"SELECT count(*) FROM group_profiles WHERE group_id=$1 AND profile_id=$2", 1, []any{group, profileA}, "binding A profile is not granted by the synthetic squad"},
		{"SELECT count(*) FROM group_profiles WHERE group_id=$1 AND profile_id=$2", 0, []any{group, profileB}, "binding B profile is granted by the synthetic squad"},
	}
	for _, check := range checks {
		var got int
		if err := f.pool.QueryRow(f.ctx, check.query, check.args...).Scan(&got); err != nil {
			t.Fatal("read synthetic squad diagnostic")
		}
		if got != check.want {
			t.Fatal(check.msg)
		}
	}
}

func t27AssertNoProductAccess(t *testing.T, f productAccessOperator, user, node uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin control-user scope snapshot")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	at := time.Now().UTC()

	// This fixture intentionally has no B profile or group grant. The existing
	// node still produces a Remove target; that is different from an explicit
	// empty inbound list on an Add target.
	target, err := subscribers.DesiredNodeMembership(f.ctx, tx, user, node, at)
	if err != nil {
		t.Fatal("read control-user desired membership")
	}
	if target == nil {
		t.Fatal("control user is missing the existing-node remove target")
	}
	if target.NodeID != node {
		t.Fatal("control user remove target points to another node")
	}
	if target.Action != subscribers.MembershipRemove {
		t.Fatal("control user without a grant is not marked for removal")
	}
	if target.Add != nil || target.CascadeAdd != nil {
		t.Fatal("control user without a grant has an add scope")
	}

	admissions, err := subscribers.NodeAdmissionsInTx(f.ctx, tx, node, at)
	if err != nil {
		t.Fatal("read control-user node admissions")
	}
	var admissionFound bool
	for _, admission := range admissions {
		if admission.UserID != user {
			continue
		}
		admissionFound = true
		if len(admission.InboundIDs) != 0 {
			t.Fatal("control user has a node admission")
		}
	}
	if !admissionFound {
		t.Fatal("control user is missing from node admissions")
	}

	roster, err := subscribers.InboundRoster(f.ctx, tx, node, at)
	if err != nil {
		t.Fatal("read control-user inbound roster")
	}
	var rosterFound bool
	for _, entry := range roster {
		if entry.Request.UserID != user.String() {
			continue
		}
		rosterFound = true
		if entry.Request.InboundIDs == nil || len(*entry.Request.InboundIDs) != 0 {
			t.Fatal("control user has a non-empty inbound roster")
		}
	}
	if !rosterFound {
		t.Fatal("control user is missing from inbound roster")
	}
}

type t27UserState struct {
	ExpireAt          time.Time
	TrafficLimitBytes int64
	SourceID          string
	XrayUUID          uuid.UUID
}

func t27FindUser(t *testing.T, f productAccessOperator, username string) uuid.UUID {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users?search="+url.QueryEscape(username)+"&limit=50", nil, f.origin)
	rows := mapObjects(body, "users")
	if status != http.StatusOK || len(rows) != 1 || mapString(rows[0], "username") != username {
		t.Fatalf("operator re-read did not find one synthetic user: HTTP %d", status)
	}
	id, err := uuid.Parse(mapString(rows[0], "id"))
	if err != nil {
		t.Fatal("operator re-read returned an invalid user id")
	}
	return id
}

func t27ReadUserState(t *testing.T, f productAccessOperator, id uuid.UUID) t27UserState {
	t.Helper()
	var state t27UserState
	if err := f.pool.QueryRow(f.ctx, `SELECT expire_at, traffic_limit_bytes, source_id, xray_uuid FROM users WHERE id=$1`, id).
		Scan(&state.ExpireAt, &state.TrafficLimitBytes, &state.SourceID, &state.XrayUUID); err != nil {
		t.Fatal("read synthetic user state")
	}
	state.ExpireAt = state.ExpireAt.UTC()
	return state
}

func t27PublicUser(t *testing.T, f productAccessOperator, id uuid.UUID) map[string]any {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+id.String(), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("read synthetic user: HTTP %d (%s)", status, responseError(body))
	}
	return map[string]any{
		"id":                  mapString(body, "id"),
		"status":              mapString(body, "status"),
		"expireAt":            mapString(body, "expireAt"),
		"trafficLimitBytes":   mapInt64(body, "trafficLimitBytes"),
		"trafficUsedBytes":    mapInt64(body, "trafficUsedBytes"),
		"trafficStrategy":     mapString(body, "trafficLimitStrategy"),
		"enabledProtocols":    body["enabledProtocols"],
		"groupIds":            body["groupIds"],
		"subscriptionRevoked": body["subRevokedAt"],
	}
}

func t27AssertUserAPI(t *testing.T, f productAccessOperator, id uuid.UUID, expiry time.Time, quota int64) {
	t.Helper()
	status, body := f.request(t, true, http.MethodGet, "/api/users/"+id.String(), nil, f.origin)
	if status != http.StatusOK {
		t.Fatalf("user API read: HTTP %d (%s)", status, responseError(body))
	}
	if mapString(body, "id") != id.String() {
		t.Fatal("user API returned the wrong user")
	}
	if !t27ParseExpiry(t, mapString(body, "expireAt")).Equal(expiry) {
		t.Fatal("user API returned the wrong paid term")
	}
	if mapInt64(body, "trafficLimitBytes") != quota {
		t.Fatal("user API returned the wrong exact GiB quota")
	}
	if mapInt64(body, "trafficUsedBytes") != 0 {
		t.Fatal("user API returned nonzero usage")
	}
}

func t27ParseExpiry(t *testing.T, raw string) time.Time {
	t.Helper()
	expiry, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal("user API returned an invalid expiry")
	}
	return expiry.UTC()
}

func t27MigrationAccount(externalID string, paidUntil time.Time, remainingBytes int64, rights []string) map[string]any {
	return map[string]any{
		"externalId":     externalID,
		"plan":           "t27-product-a",
		"status":         "active",
		"paidUntil":      paidUntil.UTC().Format(time.RFC3339),
		"remainingBytes": remainingBytes,
		"resetAt":        "2030-01-15T00:00:00Z",
		"deviceLimit":    0,
		"rights":         rights,
		"denied":         []string{},
		"leases":         []any{},
	}
}

func t27Preview(t *testing.T, current, desired map[string]any) migrationpreview.Report {
	t.Helper()
	doc := map[string]any{"schema": 1, "current": []any{}, "desired": []any{desired}}
	if current != nil {
		doc["current"] = []any{current}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal("marshal synthetic migration preview")
	}
	report, err := migrationpreview.Preview(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal("preview synthetic migration account: ", err)
	}
	return report
}

func t27AssertRawBinding(t *testing.T, raw string, user uuid.UUID, port int) {
	t.Helper()
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "vless" {
			continue
		}
		count++
		if u.Hostname() != "127.0.0.1" || u.Port() != stringPort(port) || u.User == nil || u.User.Username() != user.String() {
			t.Fatal("raw subscription contains an unexpected synthetic binding")
		}
		q := u.Query()
		if q.Get("type") != "raw" || q.Get("security") != "none" || q.Get("flow") != "" {
			t.Fatal("raw subscription contains unexpected transport parameters")
		}
	}
	if count != 1 {
		t.Fatal("raw subscription did not contain exactly one VLESS binding")
	}
}

func stringPort(port int) string {
	return strconv.Itoa(port)
}
