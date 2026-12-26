package parity_test

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

const (
	nativeReadEmail         = "native-read@example.test"
	nativeReadUsername      = "native-read-fixture"
	nativeReadToken         = "native-read-subscription"
	nativeReadTag           = "native-read-tag"
	nativeReadTelegram      = 1987654321
	nativeReadMissingNodeID = "a9257f41-350c-4e38-8d81-000000000099"
)

func TestNativeReadAccessMatrix(t *testing.T) {
	if len(shadowReadRoutes) != 43 {
		t.Fatalf("got %d shadow read routes, want 43", len(shadowReadRoutes))
	}
	slugs := make(map[string]bool, len(shadowReadRoutes))
	for _, route := range shadowReadRoutes {
		slug := nativeReadSlug(route)
		if !strings.HasPrefix(route, "GET /api/") || slugs[slug] {
			t.Fatalf("unexpected or duplicate read route %q", route)
		}
		slugs[slug] = true
	}

	// Each kind has its own real stand and miniredis, so the cases do not
	// share an IP rate-limit budget. The production limit stays in force.
	for _, kind := range []string{"session", "limited", "anonymous"} {
		withNativeOperator(t, func(f nativeOperator) {
			runNativeReadKind(t, f, kind)
		})
	}
}

func runNativeReadKind(t *testing.T, f nativeOperator, kind string) {
	t.Helper()
	ids := seedNativeReadMatrix(f)
	client := &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	var session *http.Cookie
	var token string
	switch kind {
	case "session":
		session = nativeReadSession(t, f, client)
	case "limited":
		token = f.token(
			`["regions:read","users:read"]`,
			`["GET /api/regions","GET /api/users/tags","GET /api/nodes"]`,
		)
	}
	for _, route := range shadowReadRoutes {
		t.Run(kind+"__"+nativeReadSlug(route), func(t *testing.T) {
			path := nativeReadPath(t, route, ids)
			req, err := http.NewRequestWithContext(f.ctx, http.MethodGet, f.origin+path, nil)
			if err != nil {
				t.Fatal("cannot build synthetic read request")
			}
			req.Header.Set("Accept", "application/json")
			status, code := http.StatusUnauthorized, "UNAUTHORIZED"
			switch kind {
			case "session":
				req.AddCookie(session)
				status, code = nativeReadSessionStatus(route)
			case "limited":
				req.Header.Set("Authorization", "Bearer "+token)
				status, code = http.StatusForbidden, "FORBIDDEN"
				if route == "GET /api/regions" || route == "GET /api/users/tags" {
					status, code = http.StatusOK, ""
				}
			}
			body := nativeReadResponse(t, client, req, status)
			if code == "" {
				checkNativeReadBody(t, route, ids, body)
				return
			}
			if body["error"] != code {
				t.Fatalf("response lacks expected error code %s", code)
			}
			message, _ := body["message"].(string)
			if message == "" {
				t.Fatal("response lacks error message")
			}
			if kind == "session" && route == "GET /api/nodes/:id/conn-log" &&
				message != "node "+nativeReadMissingNodeID+" not found" {
				t.Fatal("conn-log 404 must identify the missing fixture node")
			}
			if kind == "limited" && route == "GET /api/nodes" && !strings.Contains(message, "(nodes:read)") {
				t.Fatal("selected nodes operation must be denied for its missing scope")
			}
			if kind == "limited" && route == "GET /api/users" && !strings.Contains(message, "selection") {
				t.Fatal("users scope alone must not grant an unselected operation")
			}
		})
	}
}

func nativeReadSlug(route string) string {
	return strings.ReplaceAll(strings.TrimPrefix(route, "GET /"), "/", "_")
}

func nativeReadPath(t *testing.T, route string, ids map[string]string) string {
	t.Helper()
	template := strings.TrimPrefix(route, "GET ")
	parts := strings.Split(template, "/")
	values := map[string]string{
		":id":         ids[parts[2]],
		":email":      nativeReadEmail,
		":username":   nativeReadUsername,
		":token":      nativeReadToken,
		":telegramId": fmt.Sprint(nativeReadTelegram),
	}
	if route == "GET /api/nodes/:id/conn-log" {
		// This route contacts the agent for existing nodes. Use an absent UUID.
		values[":id"] = nativeReadMissingNodeID
	}
	for i, value := range parts {
		if strings.HasPrefix(value, ":") {
			if values[value] == "" {
				t.Fatalf("no typed fixture for %s in %s", value, route)
			}
			parts[i] = url.PathEscape(values[value])
		}
	}
	path := strings.Join(parts, "/")
	if !matchesReadPath(route, path) {
		t.Fatalf("fixture does not match %s", route)
	}
	if route == "GET /api/bindings/next-free-port" {
		path += "?" + url.Values{"nodeId": {ids["nodes"]}}.Encode()
	}
	return path
}

func nativeReadSessionStatus(route string) (int, string) {
	switch route {
	case "GET /api/nodes/:id/conn-log":
		return http.StatusNotFound, "NOT_FOUND"
	case "GET /api/geo-sets/:id/rollout-plan", "GET /api/geo-sets/:id/tags":
		// The seeded set exists and has no verified version.
		return http.StatusConflict, "GEO_SET_NOT_VERIFIED"
	default:
		return http.StatusOK, ""
	}
}

func nativeReadSession(t *testing.T, f nativeOperator, client *http.Client) *http.Cookie {
	t.Helper()
	password := uuid.NewString()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal("cannot hash fixture password")
	}
	f.exec("UPDATE admin_users SET password_hash=$1 WHERE id=$2", string(hash), f.admin)
	f.cleanup(func() { f.exec("DELETE FROM admin_audit_events WHERE actor_id=$1", f.admin) })
	payload, err := json.Marshal(map[string]string{"username": "fixture-" + f.admin.String(), "password": password})
	if err != nil {
		t.Fatal("cannot encode fixture login")
	}
	req, err := http.NewRequestWithContext(f.ctx, http.MethodPost, f.origin+"/api/auth/login", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal("cannot build fixture login")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("fixture login transport failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fixture login HTTP %d, want 200", resp.StatusCode)
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "iceslab_auth" && cookie.Value != "" {
			return cookie
		}
	}
	t.Fatal("fixture login did not issue an admin session cookie")
	return nil
}

func nativeReadResponse(t *testing.T, client *http.Client, req *http.Request, status int) map[string]any {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("read transport failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != status {
		t.Fatalf("HTTP %d, want %d", resp.StatusCode, status)
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		t.Fatal("expected an application/json response")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var body map[string]any
	if err != nil || len(raw) == 1<<20 || json.Unmarshal(raw, &body) != nil || len(body) == 0 {
		t.Fatal("expected a nonempty JSON object")
	}
	return body
}

func seedNativeReadMatrix(f nativeOperator) map[string]string {
	ids := make(map[string]string)
	seed := func(resource, table, insert string, args ...any) {
		id := fmt.Sprintf("a9257f41-350c-4e38-8d81-%012d", len(ids)+1)
		f.exec(insert, append([]any{id}, args...)...)
		f.cleanup(func() { f.exec("DELETE FROM "+table+" WHERE id=$1", id) })
		ids[resource] = id
	}

	seed("regions", "regions", "INSERT INTO regions(id,name,code,updated_at) VALUES($1,'Native read fixture','NATIVE-READ',now())")
	seed("nodes", "nodes", "INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'native-read-node','127.0.0.1:1','offline',decode('00','hex'),now())")
	seed("profiles", "profiles", "INSERT INTO profiles(id,name,protocol,config) VALUES($1,'native-read-profile','xray',$2::jsonb)",
		`{"network":"raw","security":"none","subprotocol":"vless"}`)
	seed("bindings", "profile_node_bindings", "INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", ids["profiles"], ids["nodes"])
	seed("hosts", "hosts", "INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'Native read fixture',now())", ids["bindings"])
	seed("cascades", "cascades", "INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'native-read-cascade',false,now())")
	seed("geo-sets", "geo_sets", "INSERT INTO geo_sets(id,name,kind,source_type,updated_at) VALUES($1,'native-read-geo','geosite','upload',now())")
	seed("named-outbounds", "named_outbounds", "INSERT INTO named_outbounds(id,name,type,config,updated_at) VALUES($1,'native-read-outbound','freedom','{}',now())")
	seed("node-policies", "node_policies", "INSERT INTO node_policies(id,name,updated_at) VALUES($1,'native-read-policy',now())")
	seed("route-policies", "route_policies", "INSERT INTO route_policies(id,name,ordinal,updated_at) VALUES($1,'native-read-route-policy',(SELECT COALESCE(max(ordinal),0)+1 FROM route_policies),now())")
	seed("routing-presets", "routing_presets", "INSERT INTO routing_presets(id,name,updated_at) VALUES($1,'native-read-routing-preset',now())")
	seed("squads", "groups", "INSERT INTO groups(id,name,updated_at) VALUES($1,'native-read-squad',now())")
	seed("users", "users", `INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at,email,telegram_id,tag)
		VALUES($1,'nread001',$2,'active',$3,'fixture','fixture','fixture','fixture',$1,now(),$4,$5,$6)`,
		nativeReadUsername, nativeReadToken, nativeReadEmail, int64(nativeReadTelegram), nativeReadTag)
	return ids
}

func checkNativeReadBody(t *testing.T, route string, ids map[string]string, body map[string]any) {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(route, "GET /api/"), "/")
	resource, endpoint := parts[0], parts[len(parts)-1]
	switch endpoint {
	case "next-free-port":
		if body["port"] != float64(8443) {
			t.Fatal("expected the next port after the fixture binding on 443")
		}
		return
	case "tags":
		for _, tag := range nativeReadArray(t, body, "tags") {
			if value, ok := tag.(string); ok && value == nativeReadTag {
				return
			}
		}
		t.Fatal("fixture tag missing from list")
	case ":email", ":telegramId":
		checkNativeReadList(t, body, "users", ids["users"])
		return
	case ":username", ":token", ":id":
		if body["id"] != ids[resource] {
			t.Fatal("card does not identify the seeded record")
		}
		return
	}

	if len(parts) == 1 {
		field := map[string]string{
			"geo-sets": "geoSets", "named-outbounds": "outbounds", "node-policies": "policies",
			"route-policies": "policies", "routing-presets": "presets",
		}[resource]
		if field == "" {
			field = resource
		}
		checkNativeReadList(t, body, field, ids[resource])
		return
	}

	// These subresources return summaries instead of a record's id.
	switch endpoint {
	case "status":
		nativeReadArray(t, body, "hops")
	case "freshness":
		if _, ok := body["total"].(float64); !ok {
			t.Fatal("freshness lacks a total count")
		}
	case "chain-secret":
		// The fixture never provisions a chain secret.
		if secret, ok := body["secret"]; !ok || secret != nil {
			t.Fatal("expected a null chain secret for the fixture")
		}
	case "exposure":
		if body["checked"] != false {
			t.Fatal("expected an unchecked exposure with no node agent")
		}
	case "policy-drawing":
		if _, ok := body["drawing"].(string); !ok {
			t.Fatal("policy drawing lacks its drawing status")
		}
	case "sync-status":
		if body["online"] != false {
			t.Fatal("expected the offline fixture node")
		}
	case "formats":
		nativeReadArray(t, body, "formats")
	case "host-fields":
		if _, ok := body["fields"].(map[string]any); !ok {
			t.Fatal("host fields lacks its fields object")
		}
	case "key-impact":
		if body["bindings"] != float64(1) {
			t.Fatal("key impact does not count the seeded binding")
		}
	case "delivery":
		if _, ok := body["routing"].(map[string]any); !ok {
			t.Fatal("delivery lacks a routing object")
		}
	case "usage":
		if body["userId"] != ids["users"] {
			t.Fatal("usage is not for the seeded user")
		}
		nativeReadArray(t, body, "days")
	default:
		t.Fatalf("no success assertion for %s", route)
	}
}

func nativeReadArray(t *testing.T, body map[string]any, field string) []any {
	t.Helper()
	items, ok := body[field].([]any)
	if !ok {
		t.Fatalf("response lacks %s array", field)
	}
	return items
}

func checkNativeReadList(t *testing.T, body map[string]any, field, id string) {
	t.Helper()
	items := nativeReadArray(t, body, field)
	for _, item := range items {
		row, _ := item.(map[string]any)
		if row["id"] == id {
			return
		}
	}
	t.Fatalf("%s does not include the seeded record", field)
}
