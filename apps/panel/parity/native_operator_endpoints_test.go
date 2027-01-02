package parity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
)

func TestNativeOperatorEndpointsAccess(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		const (
			address = "192.0.2.10"
			label   = "Endpoint fixture"
			prefix  = "native-endpoint-"
		)
		user, group, node := uuid.New(), uuid.New(), uuid.New()
		path := "/api/users/" + user.String() + "/endpoints"
		shortID := "ep-" + user.String()[:8]
		name := prefix + user.String()[:8]
		f.cleanup(func() {
			f.exec("DELETE FROM groups WHERE id=$1", group)
			f.exec("DELETE FROM users WHERE id=$1", user)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
		})
		f.exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$3,$3,'fixture-hy','fixture-wg-private','fixture-wg-public','fixture-naive',$1,now())`, user, shortID, name)
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
			VALUES($1,$2,$3,'online','fixture-node-private',now())`, node, name, address)
		f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", group, name)
		f.exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)

		addHost := func(protocol, config, transport string, port int) (uuid.UUID, uuid.UUID) {
			profile, binding, host := uuid.New(), uuid.New(), uuid.New()
			f.cleanup(func() {
				f.exec("DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", group, profile)
				f.exec("DELETE FROM hosts WHERE id=$1", host)
				f.exec("DELETE FROM profile_node_bindings WHERE id=$1", binding)
				f.exec("DELETE FROM profiles WHERE id=$1", profile)
			})
			f.exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,$3,$4::jsonb)", profile, name+"-"+protocol, protocol, config)
			f.exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,$5)", binding, profile, node, port, transport)
			f.exec("INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,$3,now())", host, binding, label)
			f.exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
			return profile, host
		}
		addHost("xray", `{"subprotocol":"vless","securityLayer":"none"}`, "tcp", 443)

		reader := f.token(`["sub:read"]`, nil)
		other := f.token(`["users:read"]`, nil)
		// Token usage accounting is throttled independently of the endpoint.
		f.exec("UPDATE api_tokens SET last_used_at=now() WHERE created_by_admin_id=$1", f.admin)

		type effects struct {
			userVersion                                  string
			history, events, devices, peers, audit, jobs int64
		}
		readEffects := func(t *testing.T) effects {
			t.Helper()
			var v effects
			err := f.pool.QueryRow(f.ctx, `
				SELECT xmin::text,
					(SELECT count(*) FROM subscription_request_history WHERE user_id=$1),
					(SELECT count(*) FROM subscription_events WHERE user_id=$1),
					(SELECT count(*) FROM hwid_user_devices WHERE user_id=$1),
					(SELECT count(*) FROM amneziawg_peers WHERE user_id=$1),
					(SELECT count(*) FROM admin_audit_events WHERE target_id=$1 OR actor_id=$2),
					(SELECT count(*) FROM panel.river_job)
				FROM users WHERE id=$1`, user, f.admin).Scan(
				&v.userVersion, &v.history, &v.events, &v.devices, &v.peers, &v.audit, &v.jobs)
			if err != nil {
				t.Fatal("cannot read endpoint fixture effects")
			}
			return v
		}
		assertRefused := func(t *testing.T, token string, wantStatus int, wantError, wantMessage string) {
			t.Helper()
			before := readEffects(t)
			status, body := f.call(http.MethodGet, path, token, "")
			if after := readEffects(t); after != before {
				t.Error("endpoint refusal changed persistent delivery state")
			}
			if status != wantStatus || len(body) != 2 || body["error"] != wantError || body["message"] != wantMessage {
				t.Fatalf("HTTP %d, want %d with only the %s refusal", status, wantStatus, wantError)
			}
		}

		t.Run("scope_grants_vless_endpoint", func(t *testing.T) {
			status, body := f.call(http.MethodGet, path, reader, "")
			rows, _ := body["endpoints"].([]any)
			if status != http.StatusOK || len(body) != 1 || len(rows) != 1 {
				t.Fatalf("HTTP %d with %d endpoints, want 200 with one", status, len(rows))
			}
			row, _ := rows[0].(map[string]any)
			if row["protocol"] != "xray" || row["subprotocol"] != "vless" || row["engine"] != "xray" ||
				row["nodeId"] != node.String() || row["host"] != address || row["port"] != float64(443) || row["label"] != label {
				t.Fatal("endpoint metadata does not match the granted host")
			}
			raw, _ := row["uri"].(string)
			uri, err := url.Parse(raw)
			if err != nil || uri.Scheme != "vless" || uri.Hostname() != address || uri.Port() != "443" || uri.User.Username() != user.String() {
				t.Fatal("endpoint URI does not address the granted host with the fixture credential")
			}
		})

		t.Run("missing_subscription_scope", func(t *testing.T) {
			assertRefused(t, other, http.StatusForbidden, "FORBIDDEN", "API token is missing the required scope (sub:read) for this route")
		})
		t.Run("anonymous", func(t *testing.T) {
			assertRefused(t, "", http.StatusUnauthorized, "UNAUTHORIZED", "Missing or invalid token")
		})

		// Keep the VLESS host granted to catch a partial response while AWG is cold.
		awg, awgHost := addHost("amneziawg", `{"subnet":"10.89.0.0/29","serverPublicKey":"fixture-public","obfuscation":{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":10,"h2":11,"h3":12,"h4":13}}`, "udp", 444)
		t.Run("cold_awg_requires_preparation", func(t *testing.T) {
			if readEffects(t).peers != 0 {
				t.Fatal("AWG fixture already has a peer")
			}
			assertRefused(t, reader, http.StatusServiceUnavailable, "ENDPOINT_PREPARATION_REQUIRED", "Endpoint preparation required")
		})
		t.Run("prepared_awg_with_existing_peer", func(t *testing.T) {
			f.cleanup(func() { f.exec("DELETE FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2", awg, user) })
			f.exec("INSERT INTO amneziawg_peers(id,profile_id,user_id,ip) VALUES($1,$2,$3,'10.89.0.2')", uuid.New(), awg, user)
			status, body := f.call(http.MethodGet, path, reader, "")
			rows, _ := body["endpoints"].([]any)
			if status != http.StatusOK || len(rows) != 2 {
				t.Fatalf("HTTP %d with %d endpoints, want 200 with two after peer preparation", status, len(rows))
			}
			selector := sha256.Sum256([]byte(awgHost.String()))
			for _, entry := range rows {
				row, _ := entry.(map[string]any)
				if row["protocol"] != "amneziawg" {
					continue
				}
				raw, _ := row["uri"].(string)
				uri, err := url.Parse(raw)
				if err != nil || uri.Scheme != "http" || uri.Host == "" || uri.Query().Get("format") != "wgconf" ||
					uri.Path != "/sub/"+name || uri.Query().Get("node") != hex.EncodeToString(selector[:4]) {
					t.Fatal("AWG URI does not select the prepared host")
				}
				return
			}
			t.Fatal("prepared AWG endpoint missing")
		})
	})
}
