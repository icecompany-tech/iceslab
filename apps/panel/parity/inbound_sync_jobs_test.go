package parity_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestRegisteredInboundSyncJobs(t *testing.T) {
	dsn := os.Getenv("MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !membershipJobsLoopback(cfg.ConnConfig.Host) || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated loopback PostgreSQL fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	const application = "iceslab-inbound-sync-fixture"
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open inbound fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("open inbound guard")
	}
	defer guard.Release()
	var empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&empty); err != nil || !empty {
		t.Fatal("could not reserve inbound fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()
	if err := guard.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM users) AND NOT EXISTS(SELECT 1 FROM nodes)
    AND NOT EXISTS(SELECT 1 FROM keygen_ca)
    AND NOT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
      AND backend_type='client backend' AND application_name IS DISTINCT FROM $1)`, application).Scan(&empty); err != nil || !empty {
		t.Fatal("inbound fixture is not a dedicated empty database")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := membership.Migrate(ctx, db, logger); err != nil {
		t.Fatal("migrate River")
	}
	if err := guard.QueryRow(ctx, "SELECT NOT EXISTS(SELECT 1 FROM panel.river_job)").Scan(&empty); err != nil || !empty {
		t.Fatal("fixture queue is not empty")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("inbound fixture SQL: %v", err)
		}
	}
	node, user, other, group := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	directA, directB, profileA, profileB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ca, signer, caPEM, _ := jobCert(t, nil, nil, 31, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, signer, 32, x509.ExtKeyUsageServerAuth)
	clientCert, _, clientPEM, clientKey := jobCert(t, ca, signer, 33, x509.ExtKeyUsageClientAuth)
	var mode atomic.Int64
	var full, partial, push atomic.Int64
	const (
		normal = iota
		skip
		retire
		unknown
		owner
	)
	agent := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/entryRosterEpoch":
			_ = json.NewEncoder(w).Encode(map[string]any{"owned": mode.Load() == owner, "epoch": strings.Repeat("a", 64)})
		case "/applyInbounds":
			var req wire.ApplyInboundsRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Inbounds) != 2 ||
				req.Inbounds[0].ID != directA.String() || req.Inbounds[1].ID != directB.String() {
				t.Error("worker did not send the native rendered bindings in port order")
				w.WriteHeader(400)
				return
			}
			push.Add(1)
			switch mode.Load() {
			case retire:
				w.WriteHeader(503)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "AWG_RETIREMENT_PENDING", "confirmedInboundIds": []string{directA.String()}, "rosterReceipt": "opaque-fixture"})
			case unknown:
				w.WriteHeader(503)
				_, _ = io.WriteString(w, `{"error":"OTHER"}`)
			case skip:
				_, _ = io.WriteString(w, `{"ok":true,"applied":1,"skipped":1}`)
			default:
				_, _ = io.WriteString(w, `{"ok":true,"applied":2,"skipped":0}`)
			}
		case "/addUsers", "/v2/addConfirmedUsers":
			var req struct {
				wire.AddUsersRequest
				Only    []string `json:"onlyInboundIds"`
				Receipt string   `json:"rosterReceipt"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Users) != 2 {
				t.Error("roster does not contain the expected active users")
				w.WriteHeader(400)
				return
			}
			scoped := r.URL.Path == "/v2/addConfirmedUsers"
			if scoped && (req.Receipt != "opaque-fixture" || len(req.Only) != 1 || req.Only[0] != directA.String()) {
				t.Error("the receipt or its full confirmed set was altered")
				w.WriteHeader(400)
				return
			}
			results := make([]map[string]any, 0, len(req.Users))
			for _, u := range req.Users {
				if u.InboundIDs == nil {
					t.Error("worker omitted explicit roster scope")
					w.WriteHeader(400)
					return
				}
				ids := *u.InboundIDs
				valid := u.UserID == other.String() && len(ids) == 0
				if u.UserID == user.String() {
					valid = len(ids) == 1 && ids[0] == directA.String()
					if !scoped && len(ids) == 2 {
						valid = (ids[0] == directA.String() && ids[1] == directB.String()) || (ids[1] == directA.String() && ids[0] == directB.String())
					}
				}
				if !valid {
					t.Error("worker expanded scope or lost the confirmed grant")
				}
				results = append(results, map[string]any{"userId": u.UserID, "ok": valid})
			}
			if scoped {
				partial.Add(1)
			} else {
				full.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		default:
			t.Error("unexpected node HTTP path")
			w.WriteHeader(404)
		}
	})
	defer agent.Close()
	defer func() {
		cleaning, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		for _, step := range []struct {
			sql  string
			vals []any
		}{
			{"DELETE FROM panel.river_job WHERE args->>'nodeId'=$1 OR kind='membership_entry_roster_sweep'", []any{node.String()}},
			{"DELETE FROM profiles WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{profileA, profileB}}},
			{"DELETE FROM nodes WHERE id=$1", []any{node}},
			{"DELETE FROM users WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{user, other}}},
			{"DELETE FROM groups WHERE id=$1", []any{group}},
			{"DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", []any{string(caPEM)}},
		} {
			if _, err := db.Exec(cleaning, step.sql, step.vals...); err != nil {
				t.Error("could not remove inbound fixture row")
			}
		}
	}()
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
	exec("INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at) VALUES($1,$2,'fixture inbound','online','fixture',now())", node, agent.Listener.Addr().String())
	for _, u := range []uuid.UUID{user, other} {
		text := u.String()
		exec(`INSERT INTO users (id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
    VALUES ($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',gen_random_uuid(),now())`, u, text[:8], text)
	}
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'inbound fixture',now())", group)
	exec("INSERT INTO group_members(user_id,group_id) VALUES($1,$2)", user, group)
	for i, ref := range []struct{ binding, profile uuid.UUID }{{directA, profileA}, {directB, profileB}} {
		exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", ref.profile, ref.profile.String())
		exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'tcp')", ref.binding, ref.profile, node, 1443+i)
		exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES(gen_random_uuid(),$1,now())", ref.binding)
		exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, ref.profile)
	}
	q, err := membership.NewQueue(db, logger)
	if err != nil {
		t.Fatal("start producer")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("open rollback fixture tx")
	}
	if err := q.EnqueueInboundSync(ctx, tx, node); err != nil {
		t.Fatalf("enqueue before rollback: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal("rollback fixture tx")
	}
	if err := db.QueryRow(ctx, "SELECT desired_revision=0 AND NOT EXISTS(SELECT 1 FROM panel.river_job) FROM nodes WHERE id=$1", node).Scan(&empty); err != nil || !empty {
		t.Fatal("queue or revision survived producer rollback")
	}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(workerCtx, db, logger) }()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop River: %v", err)
			}
		case <-time.After(16 * time.Second):
			t.Error("inbound worker did not stop")
		}
	}()
	enqueue := func() {
		t.Helper()
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return q.EnqueueInboundSync(ctx, tx, node) }); err != nil {
			t.Fatalf("commit inbound intent: %v", err)
		}
	}
	wait := func(want int64, code string) {
		t.Helper()
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
			var ready bool
			query := `SELECT desired_revision=$2 AND CASE WHEN $3='' THEN
          applied_revision=$2 AND last_inbound_sync_at>=config_changed_at AND last_inbound_sync_error IS NULL
          AND EXISTS(SELECT 1 FROM panel.river_job WHERE kind='apply_node_inbounds'
            AND args->>'nodeId'=$1::uuid::text AND (args->>'requestedRevision')::bigint=$2
            AND state='completed' AND metadata#>>'{output,state}'='acknowledged')
          ELSE applied_revision=1 AND COALESCE(last_inbound_sync_error->>'code'=$3,false) END FROM nodes WHERE id=$1`
			if err := db.QueryRow(ctx, query, node, want, code).Scan(&ready); err != nil {
				t.Fatalf("wait inbound revision: %v", err)
			}
			if ready {
				return
			}
			time.Sleep(75 * time.Millisecond)
		}
		t.Fatalf("revision %d did not reach %q", want, code)
	}
	enqueue()
	wait(1, "")
	if full.Load() != 1 || partial.Load() != 0 {
		t.Fatal("full ACK did not follow exactly one ordinary roster")
	}
	mode.Store(skip)
	enqueue()
	wait(2, "adapter-skipped")
	mode.Store(retire)
	enqueue()
	wait(3, "awg-retirement-pending")
	if full.Load() != 1 || partial.Load() != 1 {
		t.Fatal("pending retirement did not limit roster to the confirmed adapters")
	}
	mode.Store(unknown)
	enqueue()
	wait(4, "agent-unconfirmed")
	if full.Load() != 1 || partial.Load() != 1 {
		t.Fatal("generic 503 triggered a roster mutation")
	}
	before := push.Load()
	mode.Store(owner)
	enqueue()
	wait(5, "entry-owned")
	if push.Load() != before || full.Load() != 1 || partial.Load() != 1 {
		t.Fatal("full push rewrote an owned entry")
	}
	mode.Store(normal)
	enqueue()
	wait(6, "")
	if full.Load() != 2 {
		t.Fatal("latest revision did not converge")
	}
	if executable := os.Getenv("INBOUND_SYNC_AGENT_EXE"); executable != "" {
		address, events := startRealInboundAgent(t, ctx, executable, caPEM, serverPEM, serverKey, clientCert)
		exec("UPDATE nodes SET address=$2 WHERE id=$1", node, address)
		enqueue()
		wait(7, "")
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			raw, _ := os.ReadFile(events)
			if strings.Contains(string(raw), `"e":"apply"`) && strings.Contains(string(raw), user.String()) {
				t.Log("real synth-agent HTTPS handlers applied both bindings and acknowledged the scoped roster")
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("real agent recorded no apply and roster events")
			}
		}
	}

}

func startRealInboundAgent(t *testing.T, ctx context.Context, exe string, ca, cert, key []byte, client *x509.Certificate) (string, string) {
	t.Helper()
	ready, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("reserve real agent loopback port")
	}
	address := ready.Addr().String()
	port := ready.Addr().(*net.TCPAddr).Port
	if err := ready.Close(); err != nil {
		t.Fatal("release real agent port")
	}
	payload, err := json.Marshal(map[string]string{"caCertPem": string(ca), "nodeCertPem": string(cert), "nodeKeyPem": string(key),
		"panelClientFingerprint": fmt.Sprintf("%x", sha256.Sum256(client.Raw))})
	if err != nil {
		t.Fatal("encode synthetic node payload")
	}
	data, err := json.Marshal([]map[string]any{{"name": "isolated inbound fixture", "port": port, "payload": base64.RawURLEncoding.EncodeToString(payload)}})
	if err != nil {
		t.Fatal("encode synthetic fleet")
	}
	dir := t.TempDir()
	nodes, events := filepath.Join(dir, "fixture.json"), filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(nodes, data, 0600); err != nil {
		t.Fatal("write synthetic node fixture")
	}
	cmd := exec.CommandContext(ctx, exe, "-host", "127.0.0.1", "-nodes", nodes, "-events", events)
	cmd.Env = childTempEnv(os.Environ(), dir)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal("start local synth-agent")
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(75 * time.Millisecond) {
		if conn, err := net.DialTimeout("tcp4", address, 100*time.Millisecond); err == nil {
			_ = conn.Close()
			return address, events
		}
	}
	t.Fatal("synth-agent did not open its local listener")
	return "", ""
}

func childTempEnv(parent []string, dir string) []string {
	env := make([]string, 0, len(parent)+3)
	for _, item := range parent {
		key, _, ok := strings.Cut(item, "=")
		if ok && (strings.EqualFold(key, "TEMP") || strings.EqualFold(key, "TMP") || strings.EqualFold(key, "TMPDIR")) {
			continue
		}
		env = append(env, item)
	}
	return append(env, "TEMP="+dir, "TMP="+dir, "TMPDIR="+dir)
}

func TestChildTempEnvIsScoped(t *testing.T) {
	dir := t.TempDir()
	parent := []string{"PATH=fixture", "TEMP=parent-temp", "TMP=parent-tmp", "TMPDIR=parent-tmpdir"}
	got := childTempEnv(parent, dir)
	want := map[string]string{"PATH": "fixture", "TEMP": dir, "TMP": dir, "TMPDIR": dir}
	seen := make(map[string]string, len(got))
	for _, item := range got {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("malformed environment item %q", item)
		}
		if _, exists := seen[strings.ToUpper(key)]; exists {
			t.Fatalf("duplicate environment key %q", key)
		}
		seen[strings.ToUpper(key)] = value
	}
	for key, value := range want {
		if seen[key] != value {
			t.Fatalf("%s=%q, want %q", key, seen[key], value)
		}
	}
	if parent[1] != "TEMP=parent-temp" || parent[2] != "TMP=parent-tmp" || parent[3] != "TMPDIR=parent-tmpdir" {
		t.Fatal("parent environment was modified")
	}
}
