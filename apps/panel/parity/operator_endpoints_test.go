package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type endpointAnswer struct {
	Status int
	Body   json.RawMessage
}

func endpointOracle(t *testing.T, backend, dsn, redisAddr, secret string) func(string, string) endpointAnswer {
	t.Helper()
	helper, err := filepath.Abs("operator-endpoints-oracle.mjs")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", helper)
	cmd.Dir = backend
	cmd.Env = []string{"DATABASE_URL=" + dsn, "REDIS_URL=redis://" + redisAddr, "JWT_SECRET=" + secret, "NODE_ENV=test", "LOG_LEVEL=fatal", "PUBLIC_URL=http://127.0.0.1"}
	for _, k := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal("cannot start the endpoint oracle")
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait(); cancel() })
	encode, decode := json.NewEncoder(in), json.NewDecoder(out)
	return func(url, bearer string) endpointAnswer {
		t.Helper()
		var answer endpointAnswer
		if encode.Encode(map[string]string{"url": url, "bearer": bearer}) != nil || decode.Decode(&answer) != nil {
			t.Fatal("Fastify endpoint oracle unavailable")
		}
		return answer
	}
}

// Compare this candidate independently of the existing 43-route contract.
// Only synthetic users, nodes and tokens on an explicitly named empty database.
func TestOperatorEndpointsParity(t *testing.T) {
	backend := os.Getenv("ICESLAB_BACKEND")
	if backend == "" {
		t.Skip("requires the installed Fastify backend")
	}
	if !filepath.IsAbs(backend) {
		t.Fatal("expected absolute backend path")
	}
	db, dsn := admissionsTestDB(t)
	r := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	ctx := t.Context()
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	secret, admin := uuid.NewString(), uuid.New()
	clock := kernel.SystemClock{}
	verify := auth.NewVerifier([]byte(secret), auth.NewDBStore(db, rdb), clock, nil)
	run("INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,'endpoint-operator','fixture',now())", admin)
	now := clock.Now()
	session := hs256(t, map[string]any{"sub": admin.String(), "jti": uuid.NewString(), "iatMs": now.UnixMilli(), "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}, secret)
	readTS := endpointOracle(t, backend, dsn, r.Addr(), secret)
	var delegated int
	fastify := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		delegated++
		result := readTS(req.URL.Path, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(result.Status)
		_, _ = w.Write(result.Body)
	})
	mux := app.ShadowRoutes(db, rdb, clock, stubAgent{}, "parity", verify, app.UserEndpointsOptions{Origin: "http://127.0.0.1", Authoritative: fastify})
	user, other, group, node := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{user, other} {
		name := "ep-" + id.String()[:8]
		run("INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$2,$2,'client-hy','client-wg','public-wg','client-naive',$1,now())", id, name)
	}
	run("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'Endpoint node','192.0.2.10','online','operator-private-sentinel',now())", node)
	run("INSERT INTO groups(id,name,updated_at) VALUES($1,'Endpoint group',now())", group)
	run("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	type binding struct{ profile, host uuid.UUID }
	var profiles, bindings, hosts []uuid.UUID
	add := func(proto, cfg string, port int, hidden bool) binding {
		t.Helper()
		p, b, h := uuid.New(), uuid.New(), uuid.New()
		profiles = append(profiles, p)
		bindings = append(bindings, b)
		hosts = append(hosts, h)
		run("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,$3,$4::jsonb)", p, "fixture-"+p.String()[:7], proto, cfg)
		run("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'tcp')", b, p, node, port)
		run("INSERT INTO hosts(id,binding_id,remark,is_hidden,updated_at) VALUES($1,$2,'Shared label',$3,now())", h, b, hidden)
		run("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, p)
		return binding{p, h}
	}
	var tokens []uuid.UUID
	token := func(scopes string, operations any) string {
		t.Helper()
		id := uuid.New()
		tokens = append(tokens, id)
		value := "icp_" + uuid.NewString()
		hash := sha256.Sum256([]byte(value))
		run("INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id,last_used_at) VALUES($1,'endpoint token',$2,$3::jsonb,$4::jsonb,$5,now())", id, hex.EncodeToString(hash[:]), scopes, operations, admin)
		return value
	}
	t.Cleanup(func() {
		rows := []struct {
			query string
			ids   []uuid.UUID
		}{
			{"DELETE FROM api_tokens WHERE id=ANY($1)", tokens}, {"DELETE FROM groups WHERE id=ANY($1)", []uuid.UUID{group}},
			{"DELETE FROM hosts WHERE id=ANY($1)", hosts}, {"DELETE FROM profile_node_bindings WHERE id=ANY($1)", bindings},
			{"DELETE FROM amneziawg_peers WHERE user_id=ANY($1)", []uuid.UUID{user, other}},
			{"DELETE FROM profiles WHERE id=ANY($1)", profiles}, {"DELETE FROM users WHERE id=ANY($1)", []uuid.UUID{user, other}}, {"DELETE FROM nodes WHERE id=ANY($1)", []uuid.UUID{node}}, {"DELETE FROM admin_users WHERE id=ANY($1)", []uuid.UUID{admin}},
		}
		for _, row := range rows {
			if _, err := db.Exec(context.Background(), row.query, row.ids); err != nil {
				t.Error("endpoint fixture cleanup failed")
			}
		}
	})
	x := add("xray", `{"subprotocol":"vless","securityLayer":"none"}`, 443, true)
	add("hysteria", `{}`, 444, false)
	run("UPDATE hosts SET disable_for_formats=ARRAY['raw','plain','json'] WHERE id=$1", x.host)
	path := func(id string) string { return "/api/users/" + id + "/endpoints" }
	check := func(name, id, authn string, status, count, wantDelegated int) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			before := delegated
			url := path(id)
			req := httptest.NewRequest(http.MethodGet, url, nil)
			if authn != "" {
				req.Header.Set("Authorization", "Bearer "+authn)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			ts := readTS(url, authn)
			if rec.Code != status || ts.Status != status || delegated-before != wantDelegated {
				t.Fatalf("Go=%d Fastify=%d delegated=%d, expected %d/%d", rec.Code, ts.Status, delegated-before, status, wantDelegated)
			}
			got, err := decodeReadBody(rec.Body.Bytes(), rec.Header().Get("Content-Type"))
			if err != nil {
				t.Fatal("invalid Go JSON")
			}
			want, err := decodeReadBody(ts.Body, "application/json")
			if err != nil {
				t.Fatal("invalid Fastify JSON")
			}
			if !reflect.DeepEqual(got, want) {
				fields := map[string]bool{}
				differs(want, got, "body", fields)
				t.Fatalf("reply differs at %v", keys(fields))
			}
			if strings.Contains(rec.Body.String(), "operator-private-sentinel") {
				t.Fatal("server-only value escaped")
			}
			if count >= 0 {
				var tree struct{ Endpoints []map[string]any }
				if json.Unmarshal(rec.Body.Bytes(), &tree) != nil || tree.Endpoints == nil || len(tree.Endpoints) != count {
					t.Fatalf("expected %d endpoints, got %d", count, len(tree.Endpoints))
				}
			}
		})
	}
	id := user.String()
	check("operator_hidden_and_multiple_rows", id, session, 200, 2, 0)
	check("no_grants", other.String(), session, 200, 0, 0)
	check("anonymous", id, "", 401, -1, 0)
	check("read_scope", id, token(`["sub:read"]`, nil), 200, 2, 0)
	check("other_scope", id, token(`["nodes:read"]`, nil), 403, -1, 0)
	check("selected_unlisted_operation", id, token(`["*"]`, `["GET /api/users/:id/endpoints"]`), 403, -1, 0)
	check("unknown_user", uuid.NewString(), session, 404, -1, 0)
	check("invalid_id", "invalid", session, 400, -1, 0)
	run("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", group, x.host)
	check("narrow_host", id, session, 200, 1, 0)
	run("UPDATE users SET sub_revoked_at=now() WHERE id=$1", user)
	check("revoked", id, session, 403, -1, 0)
	run("UPDATE users SET sub_revoked_at=NULL, status='limited' WHERE id=$1", user)
	check("limited", id, session, 403, -1, 0)
	run("UPDATE users SET status='expired' WHERE id=$1", user)
	check("expired", id, session, 403, -1, 0)
	run("UPDATE users SET status='disabled' WHERE id=$1", user)
	check("disabled", id, session, 403, -1, 0)
	run("UPDATE users SET status='active', expire_at=now()-interval '2 hours' WHERE id=$1", user)
	check("stored_active", id, session, 200, 1, 0)
	run("DELETE FROM group_hosts WHERE group_id=$1", group)
	add("amneziawg", `{"subnet":"10.89.0.0/29","serverPublicKey":"fixture-public","obfuscation":{"jc":1,"jmin":2,"jmax":3,"s1":4,"s2":5,"h1":10,"h2":11,"h3":12,"h4":13}}`, 445, false)
	check("cold_peer_delegation", id, session, 200, 3, 1)
	check("prepared_peer_local", id, session, 200, 3, 0)
	run("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", group, user)
	check("last_grant_withdrawn", id, session, 200, 0, 0)
	run("UPDATE users SET deleted_at=now() WHERE id=$1", user)
	check("soft_deleted", id, session, 404, -1, 0)
	var history, devices int
	if err := db.QueryRow(ctx, "SELECT (SELECT count(*) FROM subscription_request_history WHERE user_id=$1),(SELECT count(*) FROM hwid_user_devices WHERE user_id=$1)", user).Scan(&history, &devices); err != nil || history != 0 || devices != 0 {
		t.Fatal("operator read affected request history or HWID")
	}
}
