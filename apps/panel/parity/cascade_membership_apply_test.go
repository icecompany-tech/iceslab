package parity_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type cascadeApplyCapture struct {
	mu       sync.Mutex
	requests [][]byte
}

func (c *cascadeApplyCapture) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("cascade agent request was not mTLS authenticated")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/entryRosterEpoch":
			_ = json.NewEncoder(w).Encode(map[string]any{"owned": false, "epoch": strings.Repeat("b", 64)})
		case "/applyInbounds":
			body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
			if err != nil {
				t.Error("read cascade apply body")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var req wire.ApplyInboundsRequest
			if json.Unmarshal(body, &req) != nil {
				t.Error("invalid cascade apply body")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			c.mu.Lock()
			c.requests = append(c.requests, bytes.Clone(body))
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "applied": len(req.Inbounds), "skipped": 0})
		case "/addUsers", "/v2/addConfirmedUsers":
			var req struct {
				Users []struct {
					UserID string `json:"userId"`
				} `json:"users"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			results := make([]map[string]any, 0, len(req.Users))
			for _, user := range req.Users {
				results = append(results, map[string]any{"userId": user.UserID, "ok": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
		default:
			t.Errorf("unexpected cascade agent route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (c *cascadeApplyCapture) latest() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.requests) == 0 {
		return nil
	}
	return bytes.Clone(c.requests[len(c.requests)-1])
}

func TestCascadeMembershipApplyUpdatesBothLocalAgents(t *testing.T) {
	dsn := os.Getenv("CASCADE_APPLY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback CASCADE_APPLY_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_cascade_apply_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated loopback PostgreSQL fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open cascade membership fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire cascade fixture guard")
	}
	defer guard.Release()
	var empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&empty); err != nil || !empty {
		t.Fatal("could not reserve cascade membership fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()
	if err := guard.QueryRow(ctx, `SELECT current_database()='iceslab_cascade_apply_test' AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend') AND NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM keygen_ca) AND NOT EXISTS(SELECT FROM panel.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("fixture is not a dedicated empty database")
	}
	// Entry rendering loads every route policy, even without group grants.
	// Isolate the port transition from the separate Geo delivery scenario.
	var policy uuid.UUID
	if err := db.QueryRow(ctx, `UPDATE route_policies SET direct_domains=ARRAY['domain:fixture.test'],block_domains='{}' WHERE ordinal=1 AND direct_domains=ARRAY['geosite:google'] AND block_domains=ARRAY['geosite:category-ads-all'] RETURNING id`).Scan(&policy); err != nil {
		t.Fatal("expected original route policy seed")
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if tag, err := db.Exec(clean, `UPDATE route_policies SET direct_domains=ARRAY['geosite:google'],block_domains=ARRAY['geosite:category-ads-all'] WHERE id=$1 AND direct_domains=ARRAY['domain:fixture.test']`, policy); err != nil || tag.RowsAffected() != 1 {
			t.Error("restore policy seed")
		}
	}()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := membership.Migrate(ctx, db, logger); err != nil {
		t.Fatal("migrate River")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("cascade fixture SQL: %v", err)
		}
	}

	ca, signer, caPEM, _ := jobCert(t, nil, nil, 81, 0)
	_, _, serverAPEM, serverAKey := jobCert(t, ca, signer, 82, x509.ExtKeyUsageServerAuth)
	_, _, serverBPEM, serverBKey := jobCert(t, ca, signer, 83, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, signer, 84, x509.ExtKeyUsageClientAuth)
	a, b, user, group := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	profileA, profileB, bindingA, bindingB := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cascade, position, direction := uuid.New(), uuid.New(), uuid.New()
	capA, capB := &cascadeApplyCapture{}, &cascadeApplyCapture{}
	agentA := jobAgent(t, ca, serverAPEM, serverAKey, capA.handler(t))
	agentB := jobAgent(t, ca, serverBPEM, serverBKey, capB.handler(t))
	defer agentA.Close()
	defer agentB.Close()
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[])", []any{[]string{a.String(), b.String()}}},
			{"DELETE FROM cascades WHERE id=$1", []any{cascade}},
			{"DELETE FROM profiles WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{profileA, profileB}}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b}}},
			{"DELETE FROM users WHERE id=$1", []any{user}},
			{"DELETE FROM groups WHERE id=$1", []any{group}},
			{"DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", []any{string(caPEM)}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("cascade fixture cleanup failed")
			}
		}
	}()
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'cascade-a',$2,'online','fixture',now()),($3,'cascade-b',$4,'online','fixture',now())", a, agentA.Listener.Addr().String(), b, agentB.Listener.Addr().String())
	exec("INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$2,'active',$2,'fixture','fixture','fixture','fixture',gen_random_uuid(),now())", user, user.String()[:8])
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'cascade-group',now())", group)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'cascade-a-profile','xray','{}'),($2,'cascade-b-profile','xray','{}')", profileA, profileB)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,1443,'tcp'),($4,$5,$6,1444,'tcp')", bindingA, profileA, a, bindingB, profileB, b)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES(gen_random_uuid(),$1,now()),(gen_random_uuid(),$2,now())", bindingA, bindingB)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2),($1,$3)", group, profileA, profileB)
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'cascade-membership',true,now())", cascade)
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", position, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", position, a)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)", direction, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", direction, b)
	exec(`INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port)
VALUES(gen_random_uuid(),$1,$2,$3,1,'shadowsocks','{"protocol":"shadowsocks","port":24000,"psk":"fixture","method":"aes-128-gcm"}',24000)`, cascade, a, b)

	queue, err := membership.NewQueue(db, logger)
	if err != nil {
		t.Fatal("create membership queue")
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return queue.EnqueueInboundSync(ctx, tx, a)
	}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		return queue.EnqueueInboundSync(ctx, tx, b)
	}); err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(workerCtx, db, logger) }()
	defer func() {
		stopWorker()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop membership worker: %v", err)
			}
		case <-time.After(16 * time.Second):
			t.Error("membership worker did not stop")
		}
	}()
	waitApplied := func(revision int64) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			var ok bool
			if err := db.QueryRow(ctx, "SELECT count(*)=2 FROM nodes n WHERE n.id IN ($1,$3) AND desired_revision=$2 AND applied_revision=$2 AND last_inbound_sync_error IS NULL AND EXISTS (SELECT FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=n.id::text AND (args->>'requestedRevision')::bigint=$2 AND state='completed' AND metadata#>>'{output,state}'='acknowledged')", a, revision, b).Scan(&ok); err != nil {
				t.Fatal(err)
			}
			if ok && capA.latest() != nil && capB.latest() != nil {
				return
			}
			time.Sleep(75 * time.Millisecond)
		}
		for _, node := range []uuid.UUID{a, b} {
			var status string
			if err := db.QueryRow(ctx, `SELECT concat_ws('/',n.desired_revision,n.applied_revision,j.state,j.metadata->'output'->>'state',j.attempt, n.last_inbound_sync_error->>'code') FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text WHERE n.id=$1 AND j.kind='apply_node_inbounds' ORDER BY j.id DESC LIMIT 1`, node).Scan(&status); err == nil {
				t.Logf("desired/applied/job/outcome/attempt/code: %s", status)
			}
		}
		t.Logf("capture lengths %d %d", len(capA.latest()), len(capB.latest()))
		t.Fatalf("revision %d did not apply to both local agents", revision)
	}
	waitApplied(1)
	oldA, oldB := capA.latest(), capB.latest()
	if err := assertCascadeApplyBody(oldA, 24000, "entry"); err != nil {
		t.Fatal(err)
	}
	if err := assertCascadeApplyBody(oldB, 24000, "exit"); err != nil {
		t.Fatal(err)
	}
	exec("DELETE FROM cascade_links WHERE cascade_id=$1", cascade)
	exec("DELETE FROM cascade_position_nodes WHERE position_id=$1", position)
	exec("DELETE FROM cascade_direction_nodes WHERE direction_id=$1", direction)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", position, b)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", direction, a)
	exec(`INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port)
VALUES(gen_random_uuid(),$1,$2,$3,1,'shadowsocks','{"protocol":"shadowsocks","port":24001,"psk":"fixture","method":"aes-128-gcm"}',24001)`, cascade, b, a)
	for _, node := range []uuid.UUID{a, b} {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return queue.EnqueueInboundSync(ctx, tx, node) }); err != nil {
			t.Fatal(err)
		}
	}
	waitApplied(2)
	newA, newB := capA.latest(), capB.latest()
	if err := assertCascadeApplyBody(newA, 24001, "exit"); err != nil {
		t.Fatal(err)
	}
	if err := assertCascadeApplyBody(newB, 24001, "entry"); err != nil {
		t.Fatal(err)
	}
}
