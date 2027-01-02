package parity_test

import (
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

func TestNativeSessionsPartialWithUnavailableNode(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		var empty bool
		if err := f.pool.QueryRow(f.ctx, "SELECT NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM keygen_ca)").Scan(&empty); err != nil || !empty {
			t.Fatal("dedicated session fixture required")
		}
		ca, signer, caPEM, _ := jobCert(t, nil, nil, 61, 0)
		_, _, serverAPEM, serverAKey := jobCert(t, ca, signer, 62, x509.ExtKeyUsageServerAuth)
		_, _, serverBPEM, serverBKey := jobCert(t, ca, signer, 63, x509.ExtKeyUsageServerAuth)
		_, _, clientPEM, clientKey := jobCert(t, ca, signer, 64, x509.ExtKeyUsageClientAuth)
		const email = "healthy@example.test"
		const address = "192.0.2.44"
		partial := jobAgent(t, ca, serverAPEM, serverAKey, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/sessions" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"complete": false,
				"rows":     []any{map[string]any{"email": email, "address": address, "lastSeen": 1700000000, "removed": false}},
				"sources":  []string{"xray"}, "ticket": strings.Repeat("a", 48),
			})
		})
		degraded := jobAgent(t, ca, serverBPEM, serverBKey, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/sessions" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "synthetic second-agent failure")
				return
			}
			w.WriteHeader(http.StatusNotFound)
		})
		defer partial.Close()
		defer degraded.Close()

		f.exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
		f.cleanup(func() { f.exec("DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM)) })
		nodeA, nodeB := uuid.New(), uuid.New()
		f.exec("INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at) VALUES($1,$2,'partial-node','online','fixture',now()),($3,$4,'failed-node','online','fixture',now())", nodeA, partial.Listener.Addr().String(), nodeB, degraded.Listener.Addr().String())
		f.cleanup(func() { f.exec("DELETE FROM nodes WHERE id IN ($1,$2)", nodeA, nodeB) })

		password := uuid.NewString()
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		if err != nil {
			t.Fatal("fixture password")
		}
		f.exec("UPDATE admin_users SET password_hash=$1 WHERE id=$2", string(hash), f.admin)
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal("cookie jar")
		}
		client := &http.Client{Jar: jar, Timeout: 6 * time.Second}
		defer client.CloseIdleConnections()
		login, err := http.NewRequestWithContext(f.ctx, http.MethodPost, f.origin+"/api/auth/login", strings.NewReader(`{"username":"fixture-`+f.admin.String()+`","password":"`+password+`"}`))
		if err != nil {
			t.Fatal("login request")
		}
		login.Header.Set("Content-Type", "application/json")
		loginResponse, err := client.Do(login)
		if err != nil {
			t.Fatal("login transport")
		}
		_ = loginResponse.Body.Close()
		if loginResponse.StatusCode != http.StatusOK {
			t.Fatalf("login status=%d", loginResponse.StatusCode)
		}

		req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, f.origin+"/api/sessions", nil)
		if err != nil {
			t.Fatal("sessions request")
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal("sessions transport")
		}
		defer response.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal("decode sessions response")
		}
		if response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d cache-control=%q", response.StatusCode, response.Header.Get("Cache-Control"))
		}
		if strings.Contains(string(mustJSON(t, body)), "synthetic second-agent failure") {
			t.Fatal("unavailable agent response leaked")
		}
		coverage, ok := body["coverage"].([]any)
		if !ok || len(coverage) != 2 {
			t.Fatalf("coverage=%#v", body["coverage"])
		}
		failed, _ := coverage[0].(map[string]any)
		partialCoverage, _ := coverage[1].(map[string]any)
		if failed["nodeId"] != nodeB.String() || failed["nodeName"] != "failed-node" || failed["state"] != "unavailable" || failed["sources"] != nil {
			t.Fatalf("failed coverage=%#v", failed)
		}
		if partialCoverage["nodeId"] != nodeA.String() || partialCoverage["nodeName"] != "partial-node" || partialCoverage["state"] != "partial" {
			t.Fatalf("partial coverage=%#v", partialCoverage)
		}
		sources, ok := partialCoverage["sources"].([]any)
		if !ok || len(sources) != 1 || sources[0] != "xray" {
			t.Fatalf("partial sources=%#v", partialCoverage["sources"])
		}
		rows, ok := body["rows"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatalf("rows=%#v", body["rows"])
		}
		row, _ := rows[0].(map[string]any)
		if row["nodeId"] != nodeA.String() || row["nodeName"] != "partial-node" || row["email"] != email || row["address"] != address || row["engine"] != "xray" {
			t.Fatalf("healthy row=%#v", row)
		}
	})
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal("marshal response")
	}
	return raw
}
