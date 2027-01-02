package parity_test

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestE4SharedTeamPostgres(t *testing.T) {
	if os.Getenv("ICESLAB_E4_SHARED_TEAM") != "1" {
		t.Skip("requires the isolated shared team bridge")
	}
	root := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_SHARED_BRIDGE_DIR"))
	teamBPath := filepath.Join(root, "team-b.uri")
	if _, err := os.Lstat(teamBPath); !os.IsNotExist(err) {
		t.Fatal("shared team bridge requires a fresh B profile path")
	}

	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, x)
		owners := [2]uuid.UUID{x.userA, x.userB}
		credentials := [2]uuid.UUID{uuid.New(), uuid.New()}
		if owners[0] == owners[1] || credentials[0] == credentials[1] ||
			credentials[0] == owners[0] || credentials[0] == owners[1] ||
			credentials[1] == owners[0] || credentials[1] == owners[1] {
			t.Fatal("shared team requires four distinct account and VLESS UUIDs")
		}
		bindings := []uuid.UUID{x.bindingA, x.bindingB}
		for i, owner := range owners {
			f.exec(`UPDATE users SET enabled_protocols='["xray"]',xray_uuid=$2 WHERE id=$1`, owner, credentials[i])
		}
		f.exec("UPDATE hosts SET address_override='127.0.0.1',security_layer='none' WHERE binding_id=ANY($1::uuid[])", bindings)
		f.exec(`UPDATE profiles p SET config=$1::jsonb
			FROM profile_node_bindings b WHERE p.id=b.profile_id AND b.id=ANY($2::uuid[])`,
			`{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`, bindings)
		f.exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", `{"personalSourceV1":true,"sharedSourceV1":true}`, x.node)
		f.login(t)
		registerE4PersonalRelay(t, f, x, root)

		product, emptyGroup := uuid.New(), uuid.New()
		assignmentIDs := [2]uuid.UUID{uuid.New(), uuid.New()}
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_personal_receipts WHERE node_id=$1 AND user_id=ANY($2::uuid[])", x.node, owners[:])
			f.exec("DELETE FROM panel.shared_exit_pools WHERE pool_id=$1", exitrights.SharedXrayPoolID(product))
			f.exec("DELETE FROM panel.product_access_assignments WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=$1", x.node)
			f.exec("DELETE FROM groups WHERE id=$1", emptyGroup)
		})
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'shared-team-no-access',now())", emptyGroup)
		assertSharedTeamMembership(t, f, x, x.group)

		put := func(path string, payload map[string]any) map[string]any {
			t.Helper()
			code, reply := f.request(t, true, http.MethodPut, path, payload, f.origin)
			if code != http.StatusOK {
				t.Fatalf("shared team operator PUT: HTTP %d (%s)", code, responseError(reply))
			}
			return reply
		}
		productPath := "/api/product-access/products/" + product.String()
		assertQueued := func(reply map[string]any, version int64) {
			t.Helper()
			if mapString(reply, "status") != "queued" || mapInt64(reply, "version") != version {
				t.Fatal("shared team write did not queue the expected version")
			}
		}
		assertQueued(put(productPath, map[string]any{
			"expectedVersion": 0, "bindingIds": []uuid.UUID{x.bindingA},
		}), 1)
		var tokens [2]string
		for i, owner := range owners {
			var credential uuid.UUID
			if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token,xray_uuid FROM users WHERE id=$1", owner).
				Scan(&tokens[i], &credential); err != nil || tokens[i] == "" || credential != credentials[i] {
				t.Fatal("shared team fixture requires independent owner credentials")
			}
			assertQueued(put("/api/product-access/assignments/"+assignmentIDs[i].String(), map[string]any{
				"expectedVersion": 0, "productId": product, "userId": owner, "denied": false, "revoked": false,
			}), 1)
		}
		if tokens[0] == tokens[1] {
			t.Fatal("shared team fixture reused a token")
		}

		address := batchRecoveryAddress{Interface: "eth0", LocalIP: "10.77.0.11", PublicIP: "1.1.1.1"}
		address.ID = exitrights.StableAddressID(x.node, address.Interface, address.LocalIP)
		saveBatchRecoveryInventory(t, f, x.node, []batchRecoveryAddress{address})

		poolPath := productPath + "/shared-pool"
		pool := put(poolPath, map[string]any{
			"action": "configure", "expectedRevision": 0, "softLimit": 50, "hardLimit": 100,
			"candidates": []map[string]any{{"addressId": address.ID, "weight": 1}},
		})
		poolRevision := assertSharedTeamPool(t, pool, x, product, address.ID, 1, nil)
		for i, owner := range owners {
			pool = put(poolPath, map[string]any{
				"action": "assign", "expectedRevision": poolRevision, "userId": owner, "squadId": x.group,
			})
			poolRevision = assertSharedTeamPool(t, pool, x, product, address.ID, poolRevision+1, owners[:i+1])
		}
		for _, id := range assignmentIDs {
			assertQueued(put("/api/product-access/assignments/"+id.String()+"/personal-source", map[string]any{
				"action": "attachShared", "expectedVersion": 1, "expectedRevision": poolRevision, "addressId": address.ID,
			}), 2)
			assertSharedDeliveryStatus(t, f, id, false)
		}

		// A fresh Sub snapshot plus the live API must both withhold 443 before ACK.
		t27AwaitFreshSubscription(t, f)
		for i, owner := range owners {
			status, raw := rawSubscription(t, f, tokens[i])
			if status != http.StatusOK || !t275RawHasOwner(raw, credentials[i], []string{"444"}) {
				t.Fatal("pre-ACK shared team RAW did not contain only the ordinary control endpoint")
			}
			assertSharedTeamEndpoints(t, mustEndpoints(t, f, owner), credentials[i], []string{"444"})
		}

		agent := startE4DeliveryBridge(t, f, x, root)
		if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
			t.Fatal("deliver both shared team grants over mTLS")
		}
		receiptA := readSharedTeamReceipt(t, f, x, owners[0], credentials[0], assignmentIDs[0], address.ID)
		receiptB := readSharedTeamReceipt(t, f, x, owners[1], credentials[1], assignmentIDs[1], address.ID)
		if receiptA.LeaseID == receiptB.LeaseID {
			t.Fatal("shared pool reused an owner's delivery ticket")
		}
		var rawBefore [2]string
		var uri [2]string
		var apiBeforeB map[string]any
		for i, owner := range owners {
			assertSharedDeliveryStatus(t, f, assignmentIDs[i], true)
			rawBefore[i] = awaitRawSubscription(t, f, tokens[i], func(raw string) bool {
				return t275RawHasOwner(raw, credentials[i], []string{"443", "444"})
			})
			uri[i] = assertPublicRawVLESSBody(t, rawBefore[i], credentials[i], x.bindingA)
			endpoints := mustEndpoints(t, f, owner)
			// The operator catalog keeps the leased 443 URI private after ACK.
			assertSharedTeamEndpoints(t, endpoints, credentials[i], []string{"444"})
			if i == 1 {
				apiBeforeB = endpoints
			}
		}

		// The runner may treat client.uri as the signal to start both clients.
		writeE4BridgeFile(t, teamBPath, uri[1])
		writeE4BridgeFile(t, filepath.Join(root, "client.uri"), uri[0])
		waitE4BridgeMarker(t, filepath.Join(root, "connected"))
		updated := put("/api/users/"+x.userA.String(), map[string]any{"groupIds": []uuid.UUID{emptyGroup}})
		groups, ok := updated["groupIds"].([]any)
		if !ok || len(groups) != 1 || groups[0] != emptyGroup.String() {
			t.Fatal("operator did not move only A to the empty group")
		}
		assertSharedTeamMembership(t, f, x, emptyGroup)
		var noProfiles bool
		if err := f.pool.QueryRow(f.ctx, `SELECT NOT EXISTS (
			SELECT FROM group_profiles WHERE group_id=$1
		)`, emptyGroup).Scan(&noProfiles); err != nil || !noProfiles {
			t.Fatal("A's replacement group must have no profiles")
		}

		if err := app.ReconcilePersonalSources(f.ctx, f.pool, agent); err != nil {
			t.Fatal("reconcile shared team after A left the group")
		}
		receipts, err := productaccess.ListPersonalReceipts(f.ctx, f.pool)
		if err != nil || len(receipts) != 1 || receipts[0].UserID != x.userB {
			t.Fatal("leaving the group did not withdraw only A's confirmed delivery")
		}
		afterB := readSharedTeamReceipt(t, f, x, x.userB, credentials[1], assignmentIDs[1], address.ID)
		if afterB.LeaseID != receiptB.LeaseID || afterB.LeaseVersion != receiptB.LeaseVersion ||
			afterB.BindingVersion != receiptB.BindingVersion {
			t.Fatal("A's departure changed B's shared delivery identity")
		}
		assertSharedDeliveryStatus(t, f, assignmentIDs[0], false)
		assertSharedDeliveryStatus(t, f, assignmentIDs[1], true)
		afterAAPI := mustEndpoints(t, f, x.userA)
		empty, ok := afterAAPI["endpoints"].([]any)
		if !ok || len(empty) != 0 {
			t.Fatal("A's old group still supplies operator endpoints")
		}

		_ = awaitRawSubscription(t, f, tokens[0], func(raw string) bool {
			return strings.TrimSpace(raw) == ""
		})
		status, raw := rawSubscription(t, f, tokens[1])
		if status != http.StatusOK || raw != rawBefore[1] || !reflect.DeepEqual(mustEndpoints(t, f, x.userB), apiBeforeB) {
			t.Fatal("A's departure changed B's subscription or endpoints")
		}
		poolStatus, poolAfter := f.request(t, true, http.MethodGet, poolPath, nil, f.origin)
		if poolStatus != http.StatusOK {
			t.Fatal("read shared team pool after withdrawal")
		}
		poolAfterRevision, _, slots := assertSharedPoolView(t, poolAfter, product, x.node, poolRevision)
		if poolAfterRevision != poolRevision || !reflect.DeepEqual(slots, mapObjects(productAccessRoot(pool), "assignments")) {
			t.Fatal("membership withdrawal changed durable reservations")
		}
		writeE4BridgeMarker(t, filepath.Join(root, "revoked"))
		waitE4BridgeMarker(t, filepath.Join(root, "done"))
	})
}

func assertSharedTeamPool(t *testing.T, body map[string]any, x productAccessFixture, product, address uuid.UUID, wantRevision int64, owners []uuid.UUID) int64 {
	t.Helper()
	revision, candidates, slots := assertSharedPoolView(t, body, product, x.node, wantRevision)
	if revision != wantRevision || len(candidates) != 1 || mapString(candidates[0], "addressId") != address.String() ||
		!mapBool(candidates[0], "confirmed") || !mapBool(candidates[0], "healthy") ||
		mapInt64(candidates[0], "assigned") != int64(len(owners)) || len(slots) != len(owners) {
		t.Fatal("shared team pool does not contain exactly the expected slots")
	}
	for _, owner := range owners {
		matches := 0
		for _, slot := range slots {
			if mapString(slot, "userId") == owner.String() && mapString(slot, "squadId") == x.group.String() &&
				mapString(slot, "addressId") == address.String() {
				matches++
			}
		}
		if matches != 1 {
			t.Fatal("shared team slot is not pinned to the expected owner, squad and address")
		}
	}
	return revision
}

func assertSharedTeamMembership(t *testing.T, f productAccessOperator, x productAccessFixture, groupA uuid.UUID) {
	t.Helper()
	var exact bool
	// An exact pair of membership rows excludes the implicit system All squad.
	err := f.pool.QueryRow(f.ctx, `SELECT count(*)=2 AND
		count(*) FILTER (WHERE user_id=$1 AND group_id=$3)=1 AND
		count(*) FILTER (WHERE user_id=$2 AND group_id=$4)=1
		FROM group_members WHERE user_id IN ($1,$2)`, x.userA, x.userB, groupA, x.group).Scan(&exact)
	if err != nil || !exact {
		t.Fatal("shared team membership is not exactly the requested pair")
	}
}

func assertSharedTeamEndpoints(t *testing.T, body map[string]any, credential uuid.UUID, ports []string) {
	raw, ok := body["endpoints"].([]any)
	endpoints := mapObjects(body, "endpoints")
	if !ok || len(raw) != len(ports) || len(endpoints) != len(raw) {
		t.Fatalf("operator endpoint count: got %d objects for %d rows, want %d (443=%t, 444=%t)",
			len(endpoints), len(raw), len(ports), endpointContainsPort(body, 443), endpointContainsPort(body, 444))
	}
	wanted := make(map[string]bool, len(ports))
	for _, port := range ports {
		wanted[port] = true
	}
	for _, endpoint := range endpoints {
		isShared := mapInt64(endpoint, "port") == 443
		uri, err := url.Parse(mapString(endpoint, "uri"))
		if err != nil || uri.Scheme != "vless" || uri.Opaque != "" || uri.Path != "" ||
			uri.Hostname() != "127.0.0.1" || mapString(endpoint, "host") != "127.0.0.1" {
			t.Fatalf("operator endpoint URI shape or host mismatch (443=%t)", isShared)
		}
		if mapString(endpoint, "protocol") != "xray" || mapString(endpoint, "subprotocol") != "vless" {
			t.Fatalf("operator endpoint protocol mismatch (443=%t)", isShared)
		}
		if uri.User == nil || uri.User.Username() != credential.String() {
			t.Fatalf("operator endpoint VLESS credential mismatch (443=%t)", isShared)
		}
		if _, hasPassword := uri.User.Password(); hasPassword {
			t.Fatalf("operator endpoint includes password userinfo (443=%t)", isShared)
		}
		port := uri.Port()
		if !wanted[port] || port != strconv.FormatInt(mapInt64(endpoint, "port"), 10) {
			t.Fatalf("operator endpoint port missing, duplicated, or inconsistent (443=%t)", isShared)
		}
		delete(wanted, port)
		query, err := url.ParseQuery(uri.RawQuery)
		if err != nil || query.Get("type") != "raw" || query.Get("security") != "none" ||
			query.Get("encryption") != "none" || query.Get("flow") != "" {
			t.Fatalf("operator endpoint VLESS query mismatch (443=%t)", isShared)
		}
	}
}

func readSharedTeamReceipt(t *testing.T, f productAccessOperator, x productAccessFixture, owner, credential, assignment, address uuid.UUID) productaccess.PersonalReceipt {
	t.Helper()
	x.userA = owner
	r := readE4PersonalReceipt(t, f, x)
	if r.Pending || r.UserID != owner || r.XrayUUID != credential || r.NodeID != x.node || r.BindingID != x.bindingA ||
		r.AssignmentID != assignment || r.AssignmentVersion != 2 || r.AddressID != address ||
		!productaccess.IsSharedTicket(r.LeaseID) || r.LeaseVersion <= 0 || r.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatal("shared team receipt does not prove its exact owner, binding and address")
	}
	return r
}
