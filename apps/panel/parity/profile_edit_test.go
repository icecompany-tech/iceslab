package parity_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5/pgxpool"
)

// An edit is complete only after its transaction has scheduled the bound node
// and the membership worker confirms the configuration and authorized roster.
func TestNativeProfileEditDelivery(t *testing.T) {
	dsn := os.Getenv("ICESLAB_PROFILE_EDIT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated profileeffects_test database")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "profileeffects_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("dedicated loopback database required")
	}
	ctx := t.Context()
	db, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal("open database")
	}
	t.Cleanup(db.Close)
	var empty bool
	if e = db.QueryRow(ctx, "SELECT NOT EXISTS(SELECT 1 FROM profiles) AND NOT EXISTS(SELECT 1 FROM keygen_ca) AND NOT EXISTS(SELECT 1 FROM users) AND NOT EXISTS(SELECT 1 FROM nodes)").Scan(&empty); e != nil || !empty {
		t.Fatal("fixture must be empty")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if e = membership.Migrate(ctx, db, log); e != nil {
		t.Fatal("migrate River")
	}
	node, prof, bind, user, group, writer, reader := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ca, signer, caPEM, _ := jobCert(t, nil, nil, 41, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, signer, 42, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, signer, 43, x509.ExtKeyUsageClientAuth)
	pushes := make(chan string, 5)
	rosters := make(chan bool, 5)
	agent := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/entryRosterEpoch":
			_ = json.NewEncoder(w).Encode(map[string]any{"owned": false, "epoch": strings.Repeat("a", 64)})
		case "/applyInbounds":
			var v wire.ApplyInboundsRequest
			if json.NewDecoder(r.Body).Decode(&v) != nil || len(v.Inbounds) != 1 || v.Inbounds[0].ID != bind.String() {
				t.Error("incorrect binding delivery")
				w.WriteHeader(400)
				return
			}
			var c struct {
				Network string `json:"network"`
			}
			if json.Unmarshal(v.Inbounds[0].Config, &c) != nil {
				t.Error("invalid rendered binding")
				w.WriteHeader(400)
				return
			}
			pushes <- c.Network
			_, _ = io.WriteString(w, `{"ok":true,"applied":1,"skipped":0}`)
		case "/addUsers":
			var v wire.AddUsersRequest
			if json.NewDecoder(r.Body).Decode(&v) != nil || len(v.Users) != 1 || v.Users[0].UserID != user.String() || v.Users[0].InboundIDs == nil || len(*v.Users[0].InboundIDs) != 1 || (*v.Users[0].InboundIDs)[0] != bind.String() {
				t.Error("incorrect bound roster")
				w.WriteHeader(400)
				return
			}
			rosters <- true
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"userId": user.String(), "ok": true}}})
		default:
			t.Error("unexpected node request", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	t.Cleanup(agent.Close)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, q, a...); e != nil {
			t.Fatal("fixture write", e)
		}
	}
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, r := range []struct {
			q string
			a any
		}{
			{"DELETE FROM api_tokens WHERE id=ANY($1::uuid[])", []uuid.UUID{reader, writer}}, {"DELETE FROM panel.river_job WHERE args->>'profileId'=$1 OR kind='membership_entry_roster_sweep'", prof.String()}, {"DELETE FROM panel.river_job WHERE args->>'nodeId'=$1", node.String()}, {"DELETE FROM profiles WHERE id=$1", prof}, {"DELETE FROM nodes WHERE id=$1", node}, {"DELETE FROM users WHERE id=$1", user}, {"DELETE FROM groups WHERE id=$1", group}, {"DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM)}} {
			if _, e := db.Exec(c, r.q, r.a); e != nil {
				t.Error("fixture cleanup", e)
			}
		}
	})
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
	exec("INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at) VALUES($1,$2,'edit fixture','online','fixture',now())", node, agent.Listener.Addr().String())
	exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,'profedit','edit-fixture','active',$2,'fixture','fixture','fixture','fixture',gen_random_uuid(),now())`, user, uuid.NewString())
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'profile edit',now())", group)
	exec("INSERT INTO group_members(user_id,group_id) VALUES($1,$2)", user, group)
	// Two ordinary PUTs establish a canonical revision for both transports.
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'profile-fixture','xray','{}')`, prof)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,1443,'tcp')", bind, prof, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES(gen_random_uuid(),$1,now())", bind)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, prof)
	token := func(id uuid.UUID, scope string) string {
		k := "icp_" + uuid.NewString()
		h := sha256.Sum256([]byte(k))
		exec("INSERT INTO api_tokens(id,name,token_hash,scopes) VALUES($1,'Profile edit token',$2,$3::jsonb)", id, hex.EncodeToString(h[:]), scope)
		return k
	}
	write := token(writer, `["profiles:write"]`)
	read := token(reader, `["profiles:read"]`)
	request := startHistoryFixture(t, dsn, settings.Notifications{WebhookURLs: []string{"https://profile-fixture.invalid/webhook"}, WebhookSecret: uuid.NewString()})
	wc, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(wc, db, log) }()
	t.Cleanup(func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(16 * time.Second):
			t.Error("worker stop timed out")
		}
	})
	path := "/api/profiles/" + prof.String()
	restore := path + "/revisions/2/restore"
	check := func(method, p, key, body string, status int) map[string]any {
		t.Helper()
		n, b := request(method, p, key, body)
		var v map[string]any
		_ = json.Unmarshal(b, &v)
		if n != status {
			t.Fatalf("got %d, expected %d: error code %v", n, status, v["error"])
		}
		return v
	}
	wait := func(rev int, network string) {
		t.Helper()
		select {
		case n := <-pushes:
			if n != network {
				t.Errorf("rendered %q, want %q", n, network)
			}
		case <-time.After(12 * time.Second):
			t.Fatal("no rendered configuration")
		}
		select {
		case <-rosters:
		case <-time.After(6 * time.Second):
			t.Fatal("no roster")
		}
		for end := time.Now().Add(6 * time.Second); ; {
			var ok bool
			e := db.QueryRow(ctx, `SELECT applied_revision=$2 AND desired_revision=$2 AND EXISTS(SELECT 1 FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1::uuid::text AND (args->>'requestedRevision')::bigint=$2 AND state='completed' AND metadata#>>'{output,state}'='acknowledged') FROM nodes WHERE id=$1`, node, rev).Scan(&ok)
			if e != nil {
				t.Fatal(e)
			}
			if ok {
				break
			}
			if time.Now().After(end) {
				t.Fatal("no durable node receipt")
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	raw := `{"config":{"security":"none","network":"raw","subprotocol":"vless"},"revisionSource":"form"}`
	ws := strings.Replace(raw, `"raw"`, `"ws"`, 1)
	bad := check("PUT", path, write, `{"name":"invalid name"}`, 400)
	if bad["error"] != "VALIDATION_ERROR" || bad["message"] != "Invalid input" {
		t.Fatal("wrong validation error envelope")
	}
	check("PUT", path, read, raw, 403)
	check("POST", restore, read, `{"expectedCurrentRevision":1}`, 403)
	v := check("PUT", path, write, raw, 200)
	if v["bindingCount"] != float64(1) || v["userCount"] != float64(1) {
		t.Errorf("profile counts %v %v", v["bindingCount"], v["userCount"])
	}
	wait(1, "raw")
	check("PUT", path, write, ws, 200)
	wait(2, "ws")
	if v := check("POST", restore, write, `{"expectedCurrentRevision":2}`, 409); v["error"] != "PROFILE_REVISION_CONFLICT" {
		t.Error("unexpected stale refusal")
	}
	check("POST", path+"/revisions/99/restore", write, `{"expectedCurrentRevision":3}`, 404)
	var noChange bool
	if e := db.QueryRow(ctx, `SELECT p.config->>'network'='ws' AND n.desired_revision=2 AND (SELECT count(*) FROM profile_revisions r WHERE r.profile_id=p.id)=3 AND (SELECT count(*) FROM panel.river_job WHERE kind='profile_updated_notification' AND args->>'profileId'=p.id::text)=2 FROM profiles p,nodes n WHERE p.id=$1 AND n.id=$2`, prof, node).Scan(&noChange); e != nil || !noChange {
		t.Fatal("refusal changed config, job count or history", e)
	}
	v = check("POST", restore, write, `{"expectedCurrentRevision":3}`, 200)
	if v["currentRevision"] != float64(4) || v["restoredFrom"] != float64(2) {
		t.Error("restore metadata")
	}
	wait(3, "raw")
	var ok bool
	if e := db.QueryRow(ctx, `SELECT p.config->>'network'='raw' AND r.kind='restored' AND r.restored_from=2 AND r.actor_type='apiToken' AND (SELECT count(*) FROM panel.river_job WHERE kind='profile_updated_notification' AND args->>'profileId'=p.id::text)=3 FROM profiles p JOIN profile_revisions r ON p.id=r.profile_id AND r.revision=4 WHERE p.id=$1`, prof).Scan(&ok); e != nil || !ok {
		t.Fatal("missing restore audit or queued notification", e)
	}
	// Restricted tokens may rotate a supplied field. An omitted private value
	// survives an ordinary save and is absent from both the DTO and history.
	sec := uuid.New()
	saved := uuid.NewString()
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'profile-secret-fixture','hysteria',jsonb_build_object('masqueradeUrl','https://a.example/','obfsPassword',$2::text))", sec, saved)
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, e := db.Exec(c, "DELETE FROM panel.river_job WHERE args->>'profileId'=$1", sec.String()); e != nil {
			t.Error("cleanup")
		}
		if _, e := db.Exec(c, "DELETE FROM profiles WHERE id=$1", sec); e != nil {
			t.Error("cleanup")
		}
	})
	for _, replace := range []bool{false, true} {
		c := map[string]any{"masqueradeUrl": "https://b.example/"}
		if replace {
			saved = uuid.NewString()
			c["obfsPassword"] = saved
		}
		b, e := json.Marshal(map[string]any{"config": c})
		if e != nil {
			t.Fatal("encode test update")
		}
		v := check("PUT", "/api/profiles/"+sec.String(), write, string(b), 200)
		c, ok := v["config"].(map[string]any)
		if !ok {
			t.Fatal("missing reply config")
		}
		if _, exposed := c["obfsPassword"]; exposed {
			t.Fatal("restricted token saw protected field")
		}
		var safe bool
		if e = db.QueryRow(ctx, "SELECT config->>'obfsPassword'=$2 AND NOT EXISTS(SELECT 1 FROM profile_revisions WHERE profile_id=$1 AND (document->'config') ? 'obfsPassword') FROM profiles WHERE id=$1", sec, saved).Scan(&safe); e != nil || !safe {
			t.Fatal("stored protection mismatch", e)
		}
	}
}
