package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type cascadeApplyCapture struct {
	mu       sync.Mutex
	requests [][]byte
	geo      bool

	geoRequiredName    string
	geoExpected        map[string]cascadeAsset
	geoNames           map[string]bool
	geoRejectOnce      bool
	geoRejected        bool
	assets             map[string]cascadeAsset
	assetGET           int
	assetPUT           int
	applyWithoutAssets bool
}

type cascadeAsset struct {
	Sha256 string
	Size   int64
}

func (c *cascadeApplyCapture) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("cascade agent request was not mTLS authenticated")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if c.geo && r.URL.Path == "/assets" {
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			c.mu.Lock()
			files := make([]map[string]any, 0, len(c.assets))
			for name, file := range c.assets {
				files = append(files, map[string]any{"name": name, "sha256": file.Sha256, "size": file.Size})
			}
			c.assetGET++
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
			return
		}
		if c.geo && strings.HasPrefix(r.URL.Path, "/assets/") {
			if r.Method != http.MethodPut {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			name := strings.TrimPrefix(r.URL.Path, "/assets/")
			body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20+1))
			if err != nil || len(body) > 64<<20 {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			sum := sha256.Sum256(body)
			got := hex.EncodeToString(sum[:])
			if r.Header.Get("X-Content-Sha256") != got {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			if expected, ok := c.geoExpected[name]; ok && expected != (cascadeAsset{Sha256: got, Size: int64(len(body))}) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			if len(c.geoNames) != 0 && !c.geoNames[name] {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			c.mu.Lock()
			if c.assets == nil {
				c.assets = make(map[string]cascadeAsset)
			}
			c.assets[name] = cascadeAsset{Sha256: got, Size: int64(len(body))}
			c.assetPUT++
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "sha256": got, "size": len(body)})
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
			needsGeo := c.geo && req.Geo != nil
			missingGeo := false
			if needsGeo {
				for name := range c.geoNames {
					if _, ok := c.assets[name]; !ok {
						missingGeo = true
						break
					}
					missingGeo = false
				}
			}
			if missingGeo {
				c.applyWithoutAssets = true
				c.mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "GEO_MISSING"})
				return
			}
			if needsGeo && c.geoRejectOnce && !c.geoRejected {
				c.geoRejected = true
				c.mu.Unlock()
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "GEO_MISSING"})
				return
			}
			c.mu.Unlock()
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

func (c *cascadeApplyCapture) geoSnapshot() (int, int, int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.assets), c.assetGET, c.assetPUT, c.applyWithoutAssets
}

func (c *cascadeApplyCapture) geoAssets() map[string]cascadeAsset {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]cascadeAsset, len(c.assets))
	for name, file := range c.assets {
		out[name] = file
	}
	return out
}

func (c *cascadeApplyCapture) wasGeoRejected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.geoRejected
}

func assertGeoApplyBody(t *testing.T, body []byte, wantGeo bool, expected cascadeAsset, uploaded map[string]cascadeAsset) {
	t.Helper()
	var req wire.ApplyInboundsRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatalf("decode geo apply: %v", err)
	}
	if !wantGeo {
		if req.Geo != nil {
			t.Fatalf("unexpected geo projection for non-entry")
		}
		return
	}
	if req.Geo == nil || len(req.Geo.Files) != 3 || req.Geo.Version == "" {
		t.Fatalf("missing geo projection")
	}
	files := make([]routing.GeoFile, 0, len(req.Geo.Files))
	wantReaders := map[string]string{"geosite.dat": "xray", "iceslab-geosite.google.json": "chain", "iceslab-geosite.category-ads-all.json": "chain"}
	wantChain := map[string]cascadeAsset{
		"iceslab-geosite.google.json":           {Sha256: "f6a1c359344eed387d3d33e96a2e7b6dca2793c996ebeb8eab5e59b1fd31d6bb", Size: 71},
		"iceslab-geosite.category-ads-all.json": {Sha256: "f6a1c359344eed387d3d33e96a2e7b6dca2793c996ebeb8eab5e59b1fd31d6bb", Size: 71},
	}
	for _, file := range req.Geo.Files {
		reader, ok := wantReaders[file.Name]
		if !ok || file.Reader != reader {
			t.Fatalf("unexpected geo asset or reader: %s", file.Name)
		}
		delete(wantReaders, file.Name)
		got, ok := uploaded[file.Name]
		if !ok || got.Sha256 != file.Sha256 || got.Size != file.Size {
			t.Fatalf("geo asset acknowledgement mismatch: %s", file.Name)
		}
		if file.Name == "geosite.dat" && (file.Sha256 != expected.Sha256 || file.Size != expected.Size) {
			t.Fatalf("geosite.dat acknowledgement mismatch")
		}
		if want, ok := wantChain[file.Name]; ok && (file.Sha256 != want.Sha256 || file.Size != want.Size) {
			t.Fatalf("chain asset mismatch: %s", file.Name)
		}
		files = append(files, routing.GeoFile{Name: file.Name, Sha256: file.Sha256, Size: int(file.Size), Reader: file.Reader})
	}
	if len(wantReaders) != 0 || len(uploaded) != 3 || routing.GeoVersionOf(files) != req.Geo.Version {
		t.Fatalf("geo version/files mismatch")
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
	runCascadeMembershipApply(t, false, false)
}

func TestCascadeMembershipGeoApply(t *testing.T) {
	runCascadeMembershipApply(t, true, false)
}

func TestCascadeMembershipGeoRetry(t *testing.T) {
	runCascadeMembershipApply(t, true, true)
}

func runCascadeMembershipApply(t *testing.T, withGeo, geoRetry bool) {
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
	if withGeo {
		_, _, cleanupGeo := seedMinimalVerifiedGeoFixtures(t, db)
		defer cleanupGeo()
		if err := db.QueryRow(ctx, `SELECT id FROM route_policies WHERE ordinal=1 AND direct_domains=ARRAY['geosite:google'] AND block_domains=ARRAY['geosite:category-ads-all']`).Scan(&policy); err != nil {
			t.Fatal("expected original route policy seed for geo")
		}
	} else if err := db.QueryRow(ctx, `UPDATE route_policies SET direct_domains=ARRAY['domain:fixture.test'],block_domains='{}' WHERE ordinal=1 AND direct_domains=ARRAY['geosite:google'] AND block_domains=ARRAY['geosite:category-ads-all'] RETURNING id`).Scan(&policy); err != nil {
		t.Fatal("expected original route policy seed")
	}
	if !withGeo {
		defer func() {
			clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			if tag, err := db.Exec(clean, `UPDATE route_policies SET direct_domains=ARRAY['geosite:google'],block_domains=ARRAY['geosite:category-ads-all'] WHERE id=$1 AND direct_domains=ARRAY['domain:fixture.test']`, policy); err != nil || tag.RowsAffected() != 1 {
				t.Error("restore policy seed")
			}
		}()
	}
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
	geoExpected := map[string]cascadeAsset{}
	if withGeo {
		geoBody := minimalGeoSiteDat()
		geoExpected["geosite.dat"] = cascadeAsset{Sha256: fmt.Sprintf("%x", sha256.Sum256(geoBody)), Size: int64(len(geoBody))}
	}
	geoNames := map[string]bool{"geosite.dat": true, "iceslab-geosite.google.json": true, "iceslab-geosite.category-ads-all.json": true}
	capA, capB := &cascadeApplyCapture{geo: withGeo, geoRequiredName: "geosite.dat", geoExpected: geoExpected, geoNames: geoNames, geoRejectOnce: geoRetry, assets: make(map[string]cascadeAsset)}, &cascadeApplyCapture{geo: withGeo, geoRequiredName: "geosite.dat", geoExpected: geoExpected, geoNames: geoNames, assets: make(map[string]cascadeAsset)}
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
			// The dedicated, initially empty queue also gets a RunOnStart sweep without a node ID.
			{"DELETE FROM panel.river_job WHERE kind='membership_entry_roster_sweep'", nil},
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
		var queueEmpty bool
		if err := db.QueryRow(clean, "SELECT NOT EXISTS (SELECT FROM panel.river_job)").Scan(&queueEmpty); err != nil || !queueEmpty {
			t.Error("cascade worker left queue rows")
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
	var retryJobID int64
	waitGeoRetry := func() {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if err := db.QueryRow(ctx, `SELECT coalesce(max(j.id),0)
FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text
WHERE n.id=$1 AND n.desired_revision=1 AND n.applied_revision<1
AND n.last_inbound_sync_error->>'code'='geo-preparation'
AND j.kind='apply_node_inbounds' AND j.args->>'requestedRevision'='1'
AND j.attempt>=1 AND j.state IN ('retryable','available','scheduled')`, a).Scan(&retryJobID); err != nil {
				t.Fatal(err)
			}
			if capA.wasGeoRejected() && retryJobID > 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("geo retry did not expose a pending River delivery")
	}
	geoPutA1 := 0
	geoPutB1 := 0
	if withGeo && geoRetry {
		waitGeoRetry()
		_, _, geoPutA1, _ = capA.geoSnapshot()
		_, _, geoPutB1, _ = capB.geoSnapshot()
	}
	waitApplied(1)
	if geoRetry {
		var confirmed bool
		if err := db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(id=$2 AND state='completed' AND attempt=2 AND metadata#>>'{output,state}'='acknowledged')
FROM panel.river_job WHERE kind='apply_node_inbounds' AND args->>'nodeId'=$1 AND args->>'requestedRevision'='1'`, a.String(), retryJobID).Scan(&confirmed); err != nil || !confirmed {
			t.Fatal("expected the original Geo job to acknowledge on its second attempt")
		}
	}
	if withGeo {
		count, gets, puts, without := capA.geoSnapshot()
		if count == 0 || gets == 0 || puts == 0 || without {
			t.Fatalf("entry agent geo assets before apply: files=%d gets=%d puts=%d without=%v", count, gets, puts, without)
		}
		want := capA.geoExpected["geosite.dat"]
		if got, ok := capA.geoAssets()["geosite.dat"]; !ok || got != want {
			t.Fatalf("entry geosite.dat acknowledgement mismatch")
		}
		_, _, exitPuts, exitWithout := capB.geoSnapshot()
		if exitPuts != 0 || exitWithout {
			t.Fatalf("exit agent received an unjustified geo PUT: puts=%d without=%v", exitPuts, exitWithout)
		}
		if !geoRetry {
			geoPutA1, geoPutB1 = puts, exitPuts
		}
	}
	oldA, oldB := capA.latest(), capB.latest()
	if withGeo {
		want := capA.geoExpected["geosite.dat"]
		assertGeoApplyBody(t, oldA, true, want, capA.geoAssets())
		assertGeoApplyBody(t, oldB, false, want, capB.geoAssets())
	}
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
	if withGeo {
		want := capA.geoExpected["geosite.dat"]
		assertGeoApplyBody(t, newA, false, want, capA.geoAssets())
		assertGeoApplyBody(t, newB, true, want, capB.geoAssets())
		_, _, putsA2, _ := capA.geoSnapshot()
		_, _, putsB2, _ := capB.geoSnapshot()
		if putsA2 != geoPutA1 || putsB2 <= geoPutB1 {
			t.Fatalf("geo upload direction mismatch: A %d->%d B %d->%d", geoPutA1, putsA2, geoPutB1, putsB2)
		}
	}
	if err := assertCascadeApplyBody(newA, 24001, "exit"); err != nil {
		t.Fatal(err)
	}
	if err := assertCascadeApplyBody(newB, 24001, "entry"); err != nil {
		t.Fatal(err)
	}
}
