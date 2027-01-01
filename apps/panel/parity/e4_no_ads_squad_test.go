package parity_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

// A dedicated database, the actual admin and public subscription listeners,
// and independent post-commit snapshots. The prepared legacy and handover entries and its
// transport endpoints are synthetic. No credential is written to test output.
func TestE4NoAdsSquadPostgres(t *testing.T) {
	withE4SubscriptionRuntime(t, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		keys := map[uuid.UUID]uuid.UUID{x.userA: uuid.New(), x.userB: uuid.New()}
		for user, key := range keys {
			f.exec("UPDATE users SET xray_uuid=$2 WHERE id=$1", user, key)
		}
		moveE4BindingBToSeparateNode(t, f, x)
		f.login(t)
		cascade, pos, policy, route, group := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
		exits := []uuid.UUID{uuid.New(), uuid.New()}
		f.cleanup(func() {
			f.exec("DELETE FROM node_policies WHERE id=$1", policy)
			f.exec("DELETE FROM group_route_policies WHERE policy_id=$1", route)
			f.exec("DELETE FROM route_policies WHERE id=$1", route)
			f.exec("DELETE FROM cascades WHERE id=$1", cascade)
			f.exec("DELETE FROM nodes WHERE id=ANY($1)", exits)
			f.exec("DELETE FROM group_profiles WHERE group_id=$1", group)
			f.exec("DELETE FROM group_members WHERE group_id=$1", group)
			f.exec("DELETE FROM groups WHERE id=$1", group)
		})
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", group, group.String())
		f.exec("UPDATE group_members SET group_id=$1 WHERE user_id=$2 AND group_id=$3", group, x.userB, x.group)
		f.exec("INSERT INTO group_profiles(group_id,profile_id) SELECT $1,profile_id FROM group_profiles WHERE group_id=$2", group, x.group)
		bindings := []uuid.UUID{x.bindingA, x.bindingB}
		f.exec("UPDATE hosts SET security_layer='none',address_override='127.0.0.1' WHERE binding_id=ANY($1)", bindings)
		f.exec(`UPDATE profiles p SET config=$1::jsonb FROM profile_node_bindings b WHERE b.profile_id=p.id AND b.id=ANY($2)`, `{"subprotocol":"vless","security":"none","securityLayer":"none","flow":""}`, bindings)
		f.exec("INSERT INTO cascades(id,name,enabled,auto_profile,updated_at) VALUES($1,$2,true,false,now())", cascade, cascade.String())
		f.exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", pos, cascade)
		f.exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, x.node)
		f.exec("INSERT INTO node_policies(id,name,updated_at) VALUES($1,$2,now())", policy, policy.String())
		f.exec("INSERT INTO route_policies(id,name,ordinal,direct_domains,block_domains,updated_at) VALUES($1,$2,23,ARRAY['domain:google.test'],ARRAY['domain:blocked.google.test','127.0.0.11/32'],now())", route, route.String())
		directions := []uuid.UUID{uuid.New(), uuid.New()}
		for i, exit := range exits {
			id := directions[i]
			f.exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online','fixture',now())", exit, exit.String(), fmt.Sprintf("192.0.2.%d", i+10))
			f.exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,$3)", id, cascade, i+1)
			f.exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", id, exit)
			f.exec("INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES($1,$2,$3,$4,$5,'shadowsocks',$6,24000)", uuid.New(), cascade, x.node, exit, i+1, `{"protocol":"shadowsocks","port":24000,"psk":"synthetic-fixture","method":"aes-128-gcm"}`)
			domains := []string{"domain:test"}
			if i == 0 {
				f.exec("INSERT INTO group_cascade_exits(group_id,cascade_id,direction_id) VALUES($1,$2,$3)", group, cascade, id)
			} else {
				domains = []string{"domain:google.test", "domain:youtube.test", "domain:gstatic.test"}
			}
			f.exec("INSERT INTO node_policy_rules(id,policy_id,position,match_domain,action_kind,action_direction_id,updated_at) VALUES($1,$2,$3,$4,'cascade',$5,now())", uuid.New(), policy, 2-i, domains, id)
		}
		// A node-wide shortcut must not bypass a narrower profile block.
		f.exec("INSERT INTO node_policy_rules(id,policy_id,position,match_domain,action_kind,updated_at) VALUES($1,$2,0,ARRAY['domain:blocked.google.test','domain:ip-guard.test'],'direct',now())", uuid.New(), policy)
		f.exec("UPDATE nodes SET policy_id=$2,desired_revision=4,applied_revision=4,last_inbound_sync_at=now(),chain_secret=$3 WHERE id=$1", x.node, policy, []byte("synthetic-chain-password"))
		// Keep a product-backed independent line in each subscriber's
		// response. The cascade binding itself remains under squad control.
		product := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.product_access_assignments WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_bindings WHERE product_id=$1", product)
			f.exec("DELETE FROM panel.product_access_products WHERE product_id=$1", product)
		})
		if code, _ := f.request(t, true, http.MethodPut, "/api/product-access/products/"+product.String(), map[string]any{"expectedVersion": 0, "bindingIds": []uuid.UUID{x.bindingB}}, f.origin); code != 200 {
			t.Fatalf("product HTTP %d", code)
		}
		for _, user := range []uuid.UUID{x.userA, x.userB} {
			if code, _ := f.request(t, true, http.MethodPut, "/api/product-access/assignments/"+uuid.NewString(), map[string]any{"expectedVersion": 0, "productId": product, "userId": user, "denied": false, "revoked": false}, f.origin); code != 200 {
				t.Fatalf("control grant HTTP %d", code)
			}
		}
		edit := func(ids []uuid.UUID) {
			t.Helper()
			code, _ := f.request(t, true, http.MethodPut, "/api/squads/"+x.group.String(), map[string]any{"policyIds": ids}, f.origin)
			if code != http.StatusOK {
				t.Fatalf("operator edit HTTP %d", code)
			}
		}
		mode := "legacy"
		var socks []json.RawMessage
		var push *wire.ApplyInboundsRequest
		secondOnly := false
		read := func(granted bool) (*wire.EntryDrawing, map[string]string) {
			t.Helper()
			marker := "snapshot-" + uuid.NewString()
			f.exec("UPDATE hosts SET remark=$1 WHERE binding_id=$2", marker, x.bindingB)
			// The control row carries a new marker on each read. It proves freshness
			// even for B, whose visible routes are deliberately unchanged.
			issued := map[string]string{}
			for _, user := range []uuid.UUID{x.userA, x.userB} {
				var token string
				if f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", user).Scan(&token) != nil {
					t.Fatal("fixture token")
				}
				want := map[string]string{}
				for _, tag := range []string{"0001", "0002", "1701", "1702"} {
					if secondOnly && user == x.userA && strings.HasSuffix(tag, "01") {
						continue
					}
					if user == x.userB && tag != "0001" || !granted && strings.HasPrefix(tag, "17") {
						continue
					}
					u := keys[user].String()
					want[tag] = u[:14] + tag + u[18:]
				}
				last := ""
				defer func() {
					if t.Failed() {
						t.Log(last)
					}
				}()
				awaitRawSubscription(t, f, token, func(raw string) bool {
					last = fmt.Sprintf("granted %t owner %t marker %t base %d second %d variants %d raw %t security %t", granted, user == x.userA, strings.Contains(raw, marker), strings.Count(raw, keys[user].String()[:14]+"0001"), strings.Count(raw, keys[user].String()[:14]+"0002"), strings.Count(raw, keys[user].String()[:14]+"17"), strings.Contains(raw, "type=raw"), strings.Contains(raw, "security=none"))
					seen := map[string]string{}
					control := false
					for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
						u, e := url.Parse(strings.TrimSpace(line))
						if e != nil || u.Scheme != "vless" || u.Hostname() != "127.0.0.1" || u.User == nil {
							return false
						}
						id := u.User.Username()
						if u.Port() == "444" {
							if control || id != keys[user].String() || !strings.Contains(u.Fragment, marker) {
								return false
							}
							control = true
							continue
						}
						if u.Port() != fmt.Sprint(x.portA) || len(id) != 36 || u.Query().Get("security") != "none" || u.Query().Get("type") != "raw" {
							return false
						}
						tag := id[14:18]
						if want[tag] != id || seen[tag] != "" {
							return false
						}
						seen[tag] = id
					}
					if !control || len(seen) != len(want) {
						return false
					}
					prefix := "A"
					if user == x.userB {
						prefix = "B"
					}
					for tag, id := range seen {
						issued[prefix+tag] = id
					}
					return true
				})
			}
			tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal("snapshot begin")
			}
			defer tx.Rollback(f.ctx)
			d, err := provision.NewEntryDrawings(tx).Of(f.ctx, x.node, time.Now())
			if err != nil || d == nil || d.Mode != mode || d.BaseDigest == "" {
				t.Fatalf("committed entry unavailable: %v", err)
			}
			if mode == "handover" {
				req, err := provision.InboundRequest(f.ctx, tx, x.node, time.Now())
				if err != nil || req == nil || req.Chain == nil || req.Chain.UserCore == nil {
					t.Fatal("missing handover push")
				}
				raw := req.Chain.UserCore.Fragments
				digest, err := wire.EntryBaseDigest(mode, raw, req.Chain)
				if err != nil || digest != d.BaseDigest {
					t.Fatal("handover geometry mismatch")
				}
				var view struct{ Outbounds []json.RawMessage }
				if json.Unmarshal(raw, &view) != nil || len(view.Outbounds) == 0 {
					t.Fatal("missing handover outbounds")
				}
				if socks == nil {
					socks = view.Outbounds
					push = req
				}
			}
			if tx.Commit(f.ctx) != nil {
				t.Fatal("snapshot commit")
			}
			return d, issued
		}
		reject := func(ids []uuid.UUID, want int) {
			t.Helper()
			for _, origin := range []string{"https://foreign.invalid", ""} {
				code, body := f.request(t, true, http.MethodPut, "/api/squads/"+x.group.String(), map[string]any{"policyIds": ids}, origin)
				var count int
				if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM group_route_policies WHERE group_id=$1 AND policy_id=$2", x.group, route).Scan(&count) != nil || count != want || code != http.StatusForbidden || body["error"] != "SAME_ORIGIN_REQUIRED" {
					t.Fatalf("expected forbidden unchanged grant, HTTP %d rows %d", code, count)
				}
			}
		}
		reject([]uuid.UUID{route}, 0)
		plain, _ := read(false)
		edit([]uuid.UUID{route})
		before, issued := read(true)
		reject([]uuid.UUID{}, 1)
		edit([]uuid.UUID{})
		after, _ := read(false)
		if !bytes.Equal(plain.RoutingRules, after.RoutingRules) || !bytes.Equal(plain.Policy, after.Policy) {
			t.Fatal("revoke failed to restore original scope")
		}
		if before.BaseDigest != after.BaseDigest || !bytes.Equal(before.Policy, after.Policy) || bytes.Equal(before.RoutingRules, after.RoutingRules) {
			t.Fatal("unexpected entry change")
		}
		// A second placement uses the panel's own SOCKS geometry. No agent
		// or production Chain process is inferred from this synthetic heartbeat.
		f.exec("UPDATE nodes SET chain_sent_at=now(),chain_status='{\"running\":true}' WHERE id=$1", x.node)
		// A lower-priority shortcut for literal addresses makes both the
		// denied and the permitted subnet control observable on the same listener.
		f.exec("INSERT INTO node_policy_rules(id,policy_id,position,match_network,action_kind,updated_at) VALUES($1,$2,3,'tcp','direct',now())", uuid.New(), policy)
		mode = "handover"
		edit([]uuid.UUID{route})
		handover, chainIssued := read(true)
		if handover.BaseDigest == before.BaseDigest || !maps.Equal(issued, chainIssued) {
			t.Fatal("handover changed public identity")
		}
		setACL := func(only bool) {
			t.Helper()
			acl := []map[string]any{}
			if only {
				acl = append(acl, map[string]any{"cascadeId": cascade, "directionIds": directions[1:]})
			}
			path := "/api/squads/" + x.group.String()
			change := map[string]any{"exitAcl": acl}
			for _, origin := range []string{"https://foreign.invalid", ""} {
				code, body := f.request(t, true, http.MethodPut, path, change, origin)
				var restricted bool
				if f.pool.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM group_cascade_exits WHERE group_id=$1 AND cascade_id=$2 AND direction_id=$3)", x.group, cascade, directions[1]).Scan(&restricted) != nil || restricted != secondOnly || code != 403 || body["error"] != "SAME_ORIGIN_REQUIRED" {
					t.Fatalf("changed direction without panel origin HTTP %d", code)
				}
			}
			code, _ := f.request(t, true, http.MethodPut, path, change, f.origin)
			if code != 200 {
				t.Fatalf("direction edit HTTP %d", code)
			}
			secondOnly = only
		}
		setACL(true)
		restricted, subset := read(true)
		if len(subset) != 3 || subset["A1702"] != issued["A1702"] || subset["A0002"] != issued["A0002"] || subset["B0001"] != issued["B0001"] || restricted.BaseDigest != handover.BaseDigest || bytes.Equal(restricted.RoutingRules, handover.RoutingRules) {
			t.Fatal("direction change scope")
		}
		setACL(false)
		edit([]uuid.UUID{})
		withdrawn, _ := read(false)
		if withdrawn.BaseDigest != handover.BaseDigest || bytes.Equal(withdrawn.RoutingRules, handover.RoutingRules) {
			t.Fatal("handover withdrawal scope")
		}
		if dir := os.Getenv("ICESLAB_NO_ADS_QUEUE_DIR"); dir != "" {
			// A separate Direct destination lets a live association exercise the
			// native exception alongside the two SOCKS directions.
			f.exec("INSERT INTO node_policy_rules(id,policy_id,position,match_ip,match_network,match_port,action_kind,updated_at) VALUES($1,$2,4,ARRAY['127.0.0.1/32'],'udp','19445','direct',now())", uuid.New(), policy)
			// Render the unprivileged test port from the actual binding.
			x.portA = 12443
			f.exec("UPDATE profile_node_bindings SET port=$1 WHERE id=$2", x.portA, x.bindingA)
			checkNoAdsQueue(t, f, x, exits, dir, issued, route, edit, setACL, read)
		}
		if dir := os.Getenv("ICESLAB_NO_ADS_SQUAD_DIR"); dir != "" {
			info, err := os.Lstat(dir)
			resolved, resolveErr := filepath.EvalSymlinks(dir)
			if err != nil || resolveErr != nil || resolved != dir || !filepath.IsAbs(dir) || !info.IsDir() || info.Mode().Perm() != 0700 {
				t.Fatal("private lab path")
			}
			data, err := json.Marshal(struct {
				A, B, KeyA, KeyB                               uuid.UUID
				Issued                                         map[string]string
				Before, After, Handover, Restricted, Withdrawn *wire.EntryDrawing
				Socks                                          []json.RawMessage
				Push                                           *wire.ApplyInboundsRequest
			}{x.userA, x.userB, keys[x.userA], keys[x.userB], issued, before, after, handover, restricted, withdrawn, socks, push})
			if err != nil {
				t.Fatal("squad encoding")
			}
			h, err := os.OpenFile(filepath.Join(dir, "drawings"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal("private handoff")
			}
			_, err = h.Write(data)
			if h.Close() != nil || err != nil {
				t.Fatal("private handoff write")
			}
		}
	})
}
