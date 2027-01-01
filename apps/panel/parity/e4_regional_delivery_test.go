package parity_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

func TestE4RegionalDeliveryPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		moveE4BindingBToSeparateNode(t, f, x)
		a, b, region, control := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		nodes := []uuid.UUID{x.node, a, b}
		var controlNode uuid.UUID
		if f.pool.QueryRow(f.ctx, "SELECT node_id FROM profile_node_bindings WHERE id=$1", x.bindingB).Scan(&controlNode) != nil {
			t.Fatal("missing control node")
		}
		name := "regional-" + region.String()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.shared_exit_region_claims WHERE region_id=$1", region)
			f.exec("DELETE FROM admin_audit_events WHERE target_kind='cascade' AND target_label=$1", name)
			f.exec("DELETE FROM cascades WHERE name=$1", name)
			f.exec("DELETE FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[]) OR args->>'userId'=ANY($2::text[])", []string{x.node.String(), a.String(), b.String(), controlNode.String()}, []string{x.userA.String(), x.userB.String()})
			f.exec("DELETE FROM panel.node_address_inventory WHERE node_id=ANY($1::uuid[])", nodes)
			f.exec("DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{a, b})
			f.exec("DELETE FROM regions WHERE id=$1", region)
			f.exec("DELETE FROM group_profiles WHERE group_id=$1", control)
			f.exec("DELETE FROM group_members WHERE group_id=$1", control)
			f.exec("DELETE FROM groups WHERE id=$1", control)
		})
		f.exec("INSERT INTO regions(id,name,code,updated_at) VALUES($1,$2,'NL',now())", region, name)
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", control, name)
		f.exec("UPDATE group_members SET group_id=$1 WHERE user_id=$2 AND group_id=$3", control, x.userB, x.group)
		f.exec("INSERT INTO group_profiles(group_id,profile_id) SELECT $1,profile_id FROM profile_node_bindings WHERE id=$2", control, x.bindingB)
		bindings := []uuid.UUID{x.bindingA, x.bindingB}
		f.exec("UPDATE hosts SET security_layer='none',address_override='127.0.0.1' WHERE binding_id=ANY($1::uuid[])", bindings)
		f.exec(`UPDATE profiles p SET config=$1::jsonb FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id=ANY($2::uuid[])`, `{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`, bindings)
		// This fixture exercises the plain direction, without an external Geo feed.
		var policy uuid.UUID
		if err := f.pool.QueryRow(f.ctx, `UPDATE route_policies SET direct_domains=ARRAY['domain:fixture.test'],block_domains='{}' WHERE ordinal=1 AND direct_domains=ARRAY['geosite:google'] AND block_domains=ARRAY['geosite:category-ads-all'] RETURNING id`).Scan(&policy); err != nil {
			t.Fatal("expected clean route policy fixture")
		}
		f.cleanup(func() {
			f.exec(`UPDATE route_policies SET direct_domains=ARRAY['geosite:google'],block_domains=ARRAY['geosite:category-ads-all'] WHERE id=$1 AND direct_domains=ARRAY['domain:fixture.test']`, policy)
		})
		var agents regionalAgents
		defer agents.start(t, f, x, region, a, b, controlNode)()
		for id, ip := range map[uuid.UUID]string{a: "208.67.212.81", b: "208.67.212.82"} {
			local := "10.61.0.10"
			saveBatchRecoveryInventory(t, f, id, []batchRecoveryAddress{{ID: exitrights.StableAddressID(id, "eth0", local), Interface: "eth0", LocalIP: local, PublicIP: ip}})
		}
		f.login(t)
		// The public reader requires a product-aware snapshot. Bind only the
		// independent direct port. The regional entry stays under squad ACLs.
		product := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", product)
		})
		if code, _ := f.request(t, true, http.MethodPut, "/api/product-access/products/"+product.String(), map[string]any{"expectedVersion": 0, "bindingIds": []uuid.UUID{x.bindingB}}, f.origin); code != 200 {
			t.Fatalf("control product status %d", code)
		}
		for _, user := range []uuid.UUID{x.userA, x.userB} {
			if code, _ := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+uuid.NewString(), map[string]any{"expectedVersion": 0, "productId": product, "userId": user, "denied": false, "revoked": false}, f.origin); code != 200 {
				t.Fatalf("control grant status %d", code)
			}
		}
		// Drain direct membership changes before reclassifying the entry.
		limit := time.Now().Add(12 * time.Second)
		for {
			var quiet bool
			if f.pool.QueryRow(f.ctx, `SELECT NOT EXISTS(SELECT FROM panel.river_job WHERE args->>'userId'=ANY($1::text[]) AND kind IN ('membership_node','membership_node_after','membership_reconcile') AND state<>'completed')`, []string{x.userA.String(), x.userB.String()}).Scan(&quiet) != nil {
				t.Fatal("membership lookup")
			}
			if quiet && agents.control.Load() == 3 {
				break
			}
			if time.Now().After(limit) {
				t.Fatalf("control ACKs %d quiet %t", agents.control.Load(), quiet)
			}
			time.Sleep(50 * time.Millisecond)
		}
		status, created := f.request(t, true, http.MethodPost, "/api/cascades", map[string]any{
			"name": name, "enabled": true,
			"positions":  []any{map[string]any{"position": 0, "nodeIds": []uuid.UUID{x.node}, "entryProtocol": "xray", "linkProtocol": "vless", "linkParams": map[string]any{"underlay": "awg"}}},
			"directions": []any{map[string]any{"countryCode": "NL", "nodeIds": []uuid.UUID{a, b}}},
		}, f.origin)
		id, err := uuid.Parse(mapString(created, "id"))
		if status != 201 || err != nil {
			t.Fatalf("regional create status %d", status)
		}
		var dir uuid.UUID
		if err = f.pool.QueryRow(f.ctx, "SELECT id FROM cascade_directions WHERE cascade_id=$1 AND tag=1", id).Scan(&dir); err != nil {
			t.Fatal("missing regional direction")
		}
		wait := func(ids []uuid.UUID) {
			t.Helper()
			until := time.Now().Add(12 * time.Second)
			for time.Now().Before(until) {
				var ok bool
				if f.pool.QueryRow(f.ctx, `SELECT count(*)=cardinality($1::uuid[]) FROM nodes n WHERE n.id=ANY($1::uuid[])
AND n.desired_revision>0 AND n.desired_revision=n.applied_revision AND n.last_inbound_sync_error IS NULL
AND EXISTS (SELECT FROM panel.river_job j WHERE j.kind='apply_node_inbounds' AND j.state='completed' AND j.args->>'nodeId'=n.id::text AND (j.args->>'requestedRevision')::bigint=n.desired_revision)`, ids).Scan(&ok) != nil {
					t.Fatal("regional revision lookup")
				}
				if ok {
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
			var code string
			_ = f.pool.QueryRow(f.ctx, "SELECT coalesce(last_inbound_sync_error->>'code','empty') FROM nodes WHERE id=$1", x.node).Scan(&code)
			t.Logf("regional code %s", code)
			t.Fatalf("regional ACK timeout roster %d tunnels %d %d %d", agents.rosters.Load(), agents.tunnels[0].Load(), agents.tunnels[1].Load(), agents.tunnels[2].Load())
		}
		wait(nodes)
		check := func(show bool) {
			t.Helper()
			// Force a distinguishable snapshot after all other ACKs. A stale
			// negative from the first queued job cannot satisfy this check.
			marker := "phase-" + uuid.NewString()
			f.exec("UPDATE hosts SET remark=$1 WHERE binding_id=$2", marker, x.bindingB)
			for _, user := range []uuid.UUID{x.userA, x.userB} {
				want := show && user == x.userA
				var token string
				if f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", user).Scan(&token) != nil {
					t.Fatal("missing regional test user")
				}
				deadline := time.Now().Add(7 * time.Second)
				ready := func(raw string) bool {
					seen := map[string]bool{}
					for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
						u, e := url.Parse(strings.TrimSpace(line))
						if e != nil || u.Scheme != "vless" || u.Hostname() != "127.0.0.1" || u.User == nil || seen[u.Port()] {
							return false
						}
						seen[u.Port()] = true
						identity := user.String()
						switch u.Port() {
						case "443":
							identity = identity[:14] + "0001" + identity[18:]
						case "444":
							if !strings.Contains(u.Fragment, marker) {
								return false
							}
						default:
							return false
						}
						if u.User.Username() != identity {
							return false
						}
					}
					return seen["444"] && seen["443"] == want
				}
				for {
					status, raw := rawSubscription(t, f, token)
					if status == 200 && ready(raw) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("regional raw show %t owner %t status %d control %t entry %t plain %d tagged %t lines %d", show, user == x.userA, status, rawHasVLESSPort(raw, "444"), rawHasVLESSPort(raw, "443"), strings.Count(raw, user.String()), strings.Contains(raw, user.String()[:14]+"0001"), len(strings.Split(strings.TrimSpace(raw), "\n")))
					}
					time.Sleep(100 * time.Millisecond)
				}
				code, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, "")
				rows := mapObjects(body, "endpoints")
				seen := map[int64]bool{}
				for _, row := range rows {
					p := mapInt64(row, "port")
					if seen[p] || (p != 443 && p != 444) || (p == 443 && mapString(row, "nodeId") != x.node.String()) || (p == 444 && mapString(row, "nodeId") != controlNode.String()) {
						t.Fatal("unexpected regional endpoint")
					}
					seen[p] = true
				}
				if code != 200 || !seen[444] || seen[443] != want {
					t.Fatalf("regional endpoints status %d control %t entry %t expected %t", code, seen[444], seen[443], want)
				}
			}
		}
		check(true)
		for _, action := range []string{"remove", "add"} {
			prior := agents.rosters.Load()
			h := &regionalHold{node: a, removing: action == "remove", seen: make(chan struct{}, 1), release: make(chan struct{})}
			agents.hold.Store(h)
			path := "/api/cascades/" + id.String() + "/regional-pool"
			payload := map[string]any{"mode": "preview", "action": action, "regionId": region, "directionId": dir, "nodeId": a}
			code, preview := f.request(t, true, http.MethodPost, path, payload, f.origin)
			if code != 200 || mapInt64(preview, "tag") != 1 || len(mapString(preview, "digest")) != 64 {
				t.Fatalf("regional preview status %d", code)
			}
			payload["mode"] = "apply"
			payload["expectedDigest"] = preview["digest"]
			code, reply := f.request(t, true, http.MethodPost, path, payload, f.origin)
			if code != 200 || mapString(reply, "status") != "queued" {
				t.Fatalf("regional apply status %d", code)
			}
			select {
			case <-h.seen:
			case <-time.After(10 * time.Second):
				t.Fatal("missing regional push")
			}
			wait([]uuid.UUID{x.node, b})
			var pending bool
			if f.pool.QueryRow(f.ctx, `SELECT n.desired_revision>n.applied_revision AND EXISTS(
SELECT FROM panel.shared_exit_region_claims c WHERE c.node_id=n.id AND c.direction_id=$2 AND c.cascade_id=$3 AND c.direction_tag=1)
FROM nodes n WHERE n.id=$1`, a, dir, id).Scan(&pending) != nil || !pending {
				t.Fatal("missing pending exit fence")
			}
			check(false)
			close(h.release)
			wait(nodes)
			if agents.rosters.Load() <= prior {
				t.Fatal("missing regional roster refresh")
			}
			check(true)
		}
	})
}
