package parity_test

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

func TestNativeLiveSessionRestart(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		var empty bool
		if err := f.pool.QueryRow(f.ctx, "SELECT NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM keygen_ca)").Scan(&empty); err != nil || !empty {
			t.Fatal("dedicated session fixture required")
		}
		ca, signer, caPEM, _ := jobCert(t, nil, nil, 51, 0)
		_, _, serverPEM, serverKey := jobCert(t, ca, signer, 52, x509.ExtKeyUsageServerAuth)
		_, _, clientPEM, clientKey := jobCert(t, ca, signer, 53, x509.ExtKeyUsageClientAuth)
		ticket := strings.Repeat("b", 48)
		const email = "session@example.test"
		const addr = "192.0.2.41"
		var reads, restarts atomic.Int32
		agent := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /sessions":
				reads.Add(1)
				rows := []any{}
				if restarts.Load() == 0 {
					rows = append(rows, map[string]any{"email": email, "address": addr, "lastSeen": 1700000000, "removed": false})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"complete": true, "rows": rows, "sources": []string{"xray"}, "ticket": ticket})
			case "POST /sessions/restart":
				var payload map[string]string
				if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["ticket"] != ticket || payload["address"] != addr || payload["email"] != email || payload["engine"] != "xray" || payload["scope"] != "all-xray-connections" {
					t.Error("unexpected restart request")
					w.WriteHeader(400)
					return
				}
				attempt := restarts.Add(1)
				if attempt == 3 {
					w.WriteHeader(503)
					return
				}
				if attempt > 1 {
					w.WriteHeader(409)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]bool{"restarted": true})
			default:
				t.Error("unexpected agent call")
				w.WriteHeader(404)
			}
		})
		defer agent.Close()
		node := uuid.New()
		f.exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
		f.cleanup(func() { f.exec("DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM)) })
		f.exec("INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at) VALUES($1,$2,'session fixture','online','fixture',now())", node, agent.Listener.Addr().String())
		f.cleanup(func() { f.exec("DELETE FROM nodes WHERE id=$1", node) })
		f.cleanup(func() { f.exec("DELETE FROM admin_audit_events WHERE actor_id=$1", f.admin) })
		path := "/api/nodes/" + node.String() + "/sessions/restart"
		if code, _ := f.call("GET", "/api/sessions", "", ""); code != 401 {
			t.Fatalf("anonymous list %d", code)
		}
		key := f.token(`["*"]`, nil)
		if code, _ := f.call("POST", path, key, "{}"); code != 403 || restarts.Load() != 0 {
			t.Fatalf("token restart %d", code)
		}
		pass := uuid.NewString()
		hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.MinCost)
		if err != nil {
			t.Fatal("fixture password")
		}
		f.exec("UPDATE admin_users SET password_hash=$1 WHERE id=$2", string(hash), f.admin)
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Timeout: 6 * time.Second}
		defer client.CloseIdleConnections()
		call := func(method, path string, data any, want int) map[string]any {
			t.Helper()
			raw, _ := json.Marshal(data)
			body := ""
			if data != nil {
				body = string(raw)
			}
			req, err := http.NewRequestWithContext(f.ctx, method, f.origin+path, strings.NewReader(body))
			if err != nil {
				t.Fatal("fixture request")
			}
			if data != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal("fixture transport")
			}
			defer res.Body.Close()
			if res.StatusCode != want {
				t.Fatalf("%s %s HTTP %d want %d", method, path, res.StatusCode, want)
			}
			if path != "/api/auth/login" && res.Header.Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
			var out map[string]any
			if json.NewDecoder(res.Body).Decode(&out) != nil {
				t.Fatal("invalid JSON")
			}
			return out
		}
		call("POST", "/api/auth/login", map[string]string{"username": "fixture-" + f.admin.String(), "password": pass}, 200)
		first := call("GET", "/api/sessions", nil, 200)
		rows, _ := first["rows"].([]any)
		if len(rows) != 1 {
			t.Fatalf("initial session count %d", len(rows))
		}
		row, _ := rows[0].(map[string]any)
		if row["nodeId"] != node.String() || row["ticket"] != ticket || row["address"] != addr || row["email"] != email {
			t.Fatal("incorrect session projection")
		}
		request := map[string]any{"engine": "xray", "scope": "all-xray-connections", "ticket": row["ticket"], "address": row["address"], "email": row["email"]}
		if call("POST", path, request, 200)["restarted"] != true {
			t.Fatal("missing restart confirmation")
		}
		after, ok := call("GET", "/api/sessions", nil, 200)["rows"].([]any)
		if !ok || len(after) != 0 || reads.Load() != 2 || restarts.Load() != 1 {
			t.Fatal("session refresh mismatch")
		}
		if call("POST", path, request, 409)["error"] != "STALE_SESSION" || restarts.Load() != 2 {
			t.Fatal("stale restart not rejected")
		}
		if call("POST", path, request, 502)["error"] != "RESTART_UNCONFIRMED" || restarts.Load() != 3 {
			t.Fatal("unconfirmed restart accepted")
		}
		f.exec("UPDATE nodes SET status='disabled' WHERE id=$1", node)
		if call("POST", path, request, 409)["error"] != "NODE_DISABLED" || restarts.Load() != 3 {
			t.Fatal("disabled node received restart")
		}
		var total, okCount, stale, disabled, failed int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*),
 count(*) FILTER (WHERE outcome='ok' AND refusal IS NULL AND detail IS NULL),
 count(*) FILTER (WHERE outcome='refused' AND refusal='STALE_SESSION' AND detail IS NULL),
 count(*) FILTER (WHERE outcome='refused' AND refusal='NODE_DISABLED' AND detail IS NULL),
 count(*) FILTER (WHERE outcome='failed' AND refusal IS NULL AND detail IS NULL)
 FROM admin_audit_events WHERE actor_id=$1 AND target_id=$2 AND action='node.sessions.restart'`, f.admin, node).Scan(&total, &okCount, &stale, &disabled, &failed); err != nil || total != 4 || okCount != 1 || stale != 1 || disabled != 1 || failed != 1 {
			t.Fatalf("audit total=%d ok=%d stale=%d disabled=%d failed=%d", total, okCount, stale, disabled, failed)
		}
	})
}
