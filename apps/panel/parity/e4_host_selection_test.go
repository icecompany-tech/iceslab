package parity_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestE4HostSelectionPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		f.login(t)
		for i, resource := range []string{"hosts", "bindings", "profiles", "nodes"} {
			t.Run(resource, func(t *testing.T) {
				x := seedHostSelection(t, f, i, false)
				if resource == "hosts" {
					x.grantIndependentB(t, f)
					checkHostSelectionEditOrder(t, f, x)
					checkHostSelectionPartialClear(t, f, x)
					x.assertPublishedScopes(t, f, false)
				}
				x.assertDelivery(t, f)
				before := x.readState(t, f)
				a := x.hosts[0]
				target := map[string]uuid.UUID{"hosts": a.id, "bindings": a.binding, "profiles": a.profile, "nodes": a.node}[resource]
				status, body := f.request(t, true, http.MethodDelete, "/api/"+resource+"/"+target.String(), nil, f.origin)
				ids, ok := body["squadIds"].([]any)
				if status != http.StatusConflict || body["error"] != "HOST_SELECTION_REQUIRED" || !ok ||
					len(ids) != 1 || ids[0] != x.squads[0].String() {
					t.Errorf("DELETE %s: HTTP %d (%s), expected HOST_SELECTION_REQUIRED with exactly the affected squad",
						resource, status, responseError(body))
				}
				if after := x.readState(t, f); after != before {
					t.Error("refused deletion changed catalog, squad grants, or queued work")
				}
				for _, h := range x.hosts {
					status, body := f.request(t, true, http.MethodGet, "/api/hosts/"+h.id.String(), nil, f.origin)
					if status != http.StatusOK || body["id"] != h.id.String() || body["bindingId"] != h.binding.String() {
						t.Errorf("operator host readback: HTTP %d (%s)", status, responseError(body))
					}
				}
				x.assertDelivery(t, f)
				if resource == "hosts" {
					x.assertPublishedScopes(t, f, false)
					// Explicitly clear A's grants in one squad edit. B must survive
					// for both owners and C must remain absent after removing A.
					status, _ = f.request(t, true, http.MethodPut, "/api/squads/"+x.squads[0].String(),
						map[string]any{"profileIds": []string{}, "hostIds": []string{}}, f.origin)
					if status != http.StatusOK {
						t.Fatalf("clear selected squad grants: HTTP %d", status)
					}
					x.assertPublishedScopes(t, f, true)
					status, _ = f.request(t, true, http.MethodDelete, "/api/hosts/"+a.id.String(), nil, f.origin)
					if status != http.StatusNoContent {
						t.Fatalf("remove unselected host: HTTP %d", status)
					}
					x.refreshSubscriptionTokens(t, f)
					x.assertPublishedScopes(t, f, true)
				}
			})
		}
		t.Run("narrow_legacy_squad_on_one_profile", func(t *testing.T) {
			x := seedHostSelection(t, f, 4, true)
			x.grantIndependentB(t, f)
			var replay u2Replay
			replay.capture(t, f, x, x.assertPublication(t, f, false, true))
			path := "/api/squads/" + x.squads[0].String()
			for _, selection := range [][]uuid.UUID{{x.hosts[0].id, x.hosts[1].id}, {x.hosts[0].id}, {}} {
				profiles := []uuid.UUID{x.hosts[1].profile}
				if len(selection) == 0 {
					profiles = []uuid.UUID{}
				}
				status, _ := f.request(t, true, http.MethodPut, path, map[string]any{
					"hostIds": selection, "profileIds": profiles,
				}, f.origin)
				if status != http.StatusOK {
					t.Fatalf("narrow legacy squad to %d hosts: HTTP %d", len(selection), status)
				}
				x.refreshSubscriptionTokens(t, f)
				replay.capture(t, f, x, x.assertPublication(t, f, len(selection) == 0, false))
				if len(selection) == 1 {
					x.assertDelivery(t, f)
					before := x.readState(t, f)
					status, body := f.request(t, true, http.MethodDelete, "/api/hosts/"+x.hosts[0].id.String(), nil, f.origin)
					if status != http.StatusConflict || body["error"] != "HOST_SELECTION_REQUIRED" || x.readState(t, f) != before {
						t.Fatal("last selection on a single profile was not protected")
					}
				}
			}
			replay.finish(t, x)
		})
	})
}

// Rotate only synthetic fixture tokens after the mutation. An older snapshot
// cannot serve these URLs, even if the set of authorized hosts is unchanged.
func (x hostSelectionFixture) refreshSubscriptionTokens(t *testing.T, f productAccessOperator) {
	t.Helper()
	tag, err := f.pool.Exec(f.ctx, "UPDATE users SET subscription_token=gen_random_uuid()::text,updated_at=now() WHERE id=ANY($1::uuid[])", x.users[:])
	if err != nil || tag.RowsAffected() != int64(len(x.users)) {
		t.Fatal("rotate subscription snapshot markers")
	}
}

// The product-aware mirror requires a v2 snapshot on cold start. Manage
// only B so the independent grant survives clearing A and cannot hide a leak
// to the unselected, unmanaged C on B's profile.
func (x hostSelectionFixture) grantIndependentB(t *testing.T, f productAccessOperator) {
	t.Helper()
	product, assignment := uuid.New(), uuid.New()
	f.cleanup(func() {
		for _, table := range []string{"product_access_assignments", "product_access_bindings", "product_access_products"} {
			if _, err := f.pool.Exec(context.Background(), "DELETE FROM panel."+table+" WHERE product_id=$1", product); err != nil {
				t.Error("clean independent host grant")
			}
		}
	})
	status, body := f.request(t, true, http.MethodPut, "/api/product-access/products/"+product.String(),
		map[string]any{"expectedVersion": 0, "bindingIds": []uuid.UUID{x.hosts[1].binding}}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("configure independent B product: HTTP %d", status)
	}
	status, body = f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+assignment.String(),
		map[string]any{"expectedVersion": 0, "productId": product, "squadId": x.squads[1], "denied": false, "revoked": false}, f.origin)
	if status != http.StatusOK || mapString(body, "status") != "queued" {
		t.Fatalf("grant independent B product: HTTP %d", status)
	}
}

// Check the real subscription mirror as well as the roster and both forms
// of membership projection. A missing/empty subscription cannot pass.
func (x hostSelectionFixture) assertPublishedScopes(t *testing.T, f productAccessOperator, cleared bool) {
	t.Helper()
	x.assertPublication(t, f, cleared, false)
}

func (x hostSelectionFixture) assertPublication(t *testing.T, f productAccessOperator, cleared, wide bool) [2]string {
	t.Helper()
	var raws [2]string
	var first []uuid.UUID
	if !cleared {
		first = []uuid.UUID{x.hosts[0].binding}
	}
	assertProductAccessScopes(t, f, productAccessFixture{node: x.nodes[0]}, map[uuid.UUID][]uuid.UUID{
		x.users[0]: first, x.users[1]: nil,
	})
	second := []uuid.UUID{x.hosts[1].binding}
	if wide {
		second = append(second, x.hosts[2].binding)
	}
	assertProductAccessScopes(t, f, productAccessFixture{node: x.nodes[1]}, map[uuid.UUID][]uuid.UUID{
		x.users[0]: second, x.users[1]: {x.hosts[1].binding},
	})
	for i, user := range x.users {
		var token string
		if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", user).Scan(&token); err != nil || token == "" {
			t.Fatal("read synthetic subscription token")
		}
		want := x.hosts[i:2]
		if cleared {
			want = x.hosts[1:2]
		} else if wide && i == 0 {
			want = x.hosts[:]
		}
		raws[i] = awaitRawSubscription(t, f, token, func(raw string) bool {
			if (!wide || i != 0) && strings.Contains(raw, x.hosts[2].address+":"+strconv.Itoa(x.hosts[2].port)) {
				t.Fatalf("user %d received the unselected third host during convergence", i+1)
			}
			remaining := make(map[string]bool, len(want))
			for _, h := range want {
				remaining[h.address+":"+strconv.Itoa(h.port)] = true
			}
			for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
				u, err := url.Parse(strings.TrimSpace(line))
				if err != nil || u.Scheme != "vless" || u.User == nil || u.User.Username() != user.String() || !remaining[u.Host] {
					return false
				}
				query := u.Query()
				if query.Get("type") != "raw" || query.Get("security") != "none" || query.Get("flow") != "" {
					return false
				}
				delete(remaining, u.Host)
			}
			return len(remaining) == 0
		})
	}
	return raws
}

type hostSelectionHost struct {
	id, binding, profile, node uuid.UUID
	label, address             string
	port                       int
}

type hostSelectionFixture struct {
	hosts    [3]hostSelectionHost
	squads   [2]uuid.UUID
	users    [2]uuid.UUID
	profiles [2]uuid.UUID
	nodes    [2]uuid.UUID
}

func seedHostSelection(t *testing.T, f productAccessOperator, index int, legacy bool) hostSelectionFixture {
	t.Helper()
	x := hostSelectionFixture{
		squads: [2]uuid.UUID{uuid.New(), uuid.New()}, users: [2]uuid.UUID{uuid.New(), uuid.New()},
		profiles: [2]uuid.UUID{uuid.New(), uuid.New()}, nodes: [2]uuid.UUID{uuid.New(), uuid.New()},
	}
	prefix := "u2-" + x.squads[0].String()[:8]
	addresses := [2]string{fmt.Sprintf("192.0.2.%d", 40+index*2), fmt.Sprintf("192.0.2.%d", 41+index*2)}
	x.hosts = [3]hostSelectionHost{
		{uuid.New(), uuid.New(), x.profiles[0], x.nodes[0], prefix + "-a", addresses[0], 24443},
		{uuid.New(), uuid.New(), x.profiles[1], x.nodes[1], prefix + "-b", addresses[1], 24444},
		{uuid.New(), uuid.New(), x.profiles[1], x.nodes[1], prefix + "-c", addresses[1], 24445},
	}
	f.cleanup(func() {
		remove := func(query string, ids []uuid.UUID) {
			if _, err := f.pool.Exec(context.Background(), query, ids); err != nil {
				t.Error("U2 fixture cleanup failed")
			}
		}
		remove("DELETE FROM groups WHERE id=ANY($1::uuid[])", x.squads[:])
		remove("DELETE FROM users WHERE id=ANY($1::uuid[])", x.users[:])
		remove("DELETE FROM hosts WHERE id=ANY($1::uuid[])", []uuid.UUID{x.hosts[0].id, x.hosts[1].id, x.hosts[2].id})
		remove("DELETE FROM profile_node_bindings WHERE id=ANY($1::uuid[])", []uuid.UUID{x.hosts[0].binding, x.hosts[1].binding, x.hosts[2].binding})
		remove("DELETE FROM profiles WHERE id=ANY($1::uuid[])", x.profiles[:])
		remove("DELETE FROM nodes WHERE id=ANY($1::uuid[])", x.nodes[:])
	})
	for i := range x.nodes {
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
			VALUES($1,$2,$3,'online',decode('00','hex'),now(),now())`, x.nodes[i], fmt.Sprintf("%s-node-%d", prefix, i), addresses[i])
		f.exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray',$3::jsonb)`,
			x.profiles[i], fmt.Sprintf("%s-profile-%d", prefix, i), `{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`)
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", x.squads[i], fmt.Sprintf("%s-squad-%d", prefix, i))
		name := fmt.Sprintf("%s-user-%d", prefix, i)
		f.exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at)
			VALUES($1,$2,$3,'active',$4,'fixture-hy','fixture-wg-private','fixture-wg-public','fixture-naive',$1,'["xray"]'::jsonb,now())`,
			x.users[i], fmt.Sprintf("%s-%d", prefix, i), name, uuid.NewString())
	}
	if legacy {
		x.hosts[0].profile = x.hosts[1].profile
	}
	for _, h := range x.hosts {
		f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'tcp')",
			h.binding, h.profile, h.node, h.port)
		f.exec("INSERT INTO hosts(id,binding_id,remark,security_layer,updated_at) VALUES($1,$2,$3,'none',now())",
			h.id, h.binding, h.label)
	}
	f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$3),($2,$4)",
		x.squads[0], x.squads[1], x.users[0], x.users[1])
	if legacy {
		// Only one profile is granted. No host rows for the first squad
		// means all three hosts. The second squad always selects B.
		f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$3),($2,$3)",
			x.squads[0], x.squads[1], x.hosts[1].profile)
		f.exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", x.squads[1], x.hosts[1].id)
		return x
	}
	// Removing A's profile leaves its squad entitled to the other profile.
	// With the last explicit selection gone, C would become visible.
	f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$3),($1,$4),($2,$4)",
		x.squads[0], x.squads[1], x.profiles[0], x.profiles[1])
	f.exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$3),($2,$4)",
		x.squads[0], x.squads[1], x.hosts[0].id, x.hosts[1].id)
	return x
}

type hostSelectionState struct {
	hosts, bindings, profiles, nodes, selections, grants, members string
	jobs                                                          int64
}

func (x hostSelectionFixture) readState(t *testing.T, f productAccessOperator) hostSelectionState {
	t.Helper()
	var state hostSelectionState
	err := f.pool.QueryRow(f.ctx, `
		SELECT
			ARRAY(SELECT id::text || ':' || binding_id::text FROM hosts WHERE id=ANY($1::uuid[]) ORDER BY id)::text,
			ARRAY(SELECT id::text || ':' || profile_id::text || ':' || node_id::text FROM profile_node_bindings WHERE id=ANY($2::uuid[]) ORDER BY id)::text,
			ARRAY(SELECT id FROM profiles WHERE id=ANY($3::uuid[]) ORDER BY id)::text,
			ARRAY(SELECT id::text || ':' || desired_revision::text FROM nodes WHERE id=ANY($4::uuid[]) AND deleted_at IS NULL ORDER BY id)::text,
			ARRAY(SELECT group_id::text || ':' || host_id::text FROM group_hosts WHERE group_id=ANY($5::uuid[]) ORDER BY group_id,host_id)::text,
			ARRAY(SELECT group_id::text || ':' || profile_id::text FROM group_profiles WHERE group_id=ANY($5::uuid[]) ORDER BY group_id,profile_id)::text,
			ARRAY(SELECT group_id::text || ':' || user_id::text FROM group_members WHERE group_id=ANY($5::uuid[]) ORDER BY group_id,user_id)::text,
			(SELECT count(*) FROM panel.river_job)`,
		[]uuid.UUID{x.hosts[0].id, x.hosts[1].id, x.hosts[2].id},
		[]uuid.UUID{x.hosts[0].binding, x.hosts[1].binding, x.hosts[2].binding}, x.profiles[:], x.nodes[:], x.squads[:],
	).Scan(&state.hosts, &state.bindings, &state.profiles, &state.nodes, &state.selections, &state.grants, &state.members, &state.jobs)
	if err != nil {
		t.Fatal("could not read U2 catalog and rights")
	}
	return state
}

func (x hostSelectionFixture) assertDelivery(t *testing.T, f productAccessOperator) {
	t.Helper()
	for i, user := range x.users {
		want := x.hosts[i:2]
		status, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String()+"/endpoints", nil, f.origin)
		rows, ok := body["endpoints"].([]any)
		if status != http.StatusOK || !ok || len(rows) != len(want) {
			t.Errorf("user %d endpoint delivery: HTTP %d (%s), count %d, want %d", i+1, status, responseError(body), len(rows), len(want))
			continue
		}
		seen := make(map[int]bool, len(want))
		for _, item := range rows {
			row, _ := item.(map[string]any)
			port := int(mapInt64(row, "port"))
			var granted *hostSelectionHost
			for j := range want {
				if want[j].port == port {
					granted = &want[j]
					break
				}
			}
			if granted == nil || seen[port] {
				t.Errorf("user %d received unexpected or duplicate port %d", i+1, port)
				continue
			}
			seen[port] = true
			link, err := url.Parse(mapString(row, "uri"))
			if row["nodeId"] != granted.node.String() || row["label"] != granted.label ||
				row["host"] != granted.address || row["protocol"] != "xray" || row["subprotocol"] != "vless" ||
				err != nil || link.Scheme != "vless" || link.Hostname() != granted.address ||
				link.Port() != strconv.Itoa(granted.port) || link.User == nil || link.User.Username() != user.String() {
				t.Errorf("user %d endpoint did not match granted host and credential on port %d", i+1, port)
			}
		}
	}
}
