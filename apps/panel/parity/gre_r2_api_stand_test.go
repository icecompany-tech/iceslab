package parity_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGREP2APIStandRejectsUnappliedGRE exercises the real Go API stand on a
// dedicated PostgreSQL database. The synthetic agents are real loopback HTTPS
// servers with the same mTLS shape used by UserTransport; no production node
// or external service is contacted.
func TestGREP2APIStandRejectsUnappliedGRE(t *testing.T) {
	dsn := os.Getenv("ICESLAB_GRE_R2_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated migrated ICESLAB_GRE_R2_TEST_DATABASE_URL")
	}
	if !greR2DatabaseAllowed(dsn) {
		t.Fatal("requires loopback iceslab_gre_r2_test")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open GRE R2 database: ", err)
	}
	t.Cleanup(db.Close)
	greR2AssertPreBootstrap(t, ctx, db)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "db", "migrations")), log); err != nil {
		t.Fatal("bootstrap stand schema: ", err)
	}
	greR2AssertFresh(t, ctx, db)

	pki := greR2NewPKI(t)
	ready := greR2AgentServer(t, pki, true)
	readyPeer := greR2AgentServer(t, pki, true)
	legacy := greR2AgentServer(t, pki, false)
	defer ready.Close()
	defer readyPeer.Close()
	defer legacy.Close()

	admin, token := greR2SeedFixture(t, ctx, db, pki, ready, readyPeer, legacy)
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := db.Exec(clean, "DELETE FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[])", []string{ready.node.String(), readyPeer.node.String(), legacy.node.String()}); err != nil {
			t.Error("GRE R2 job cleanup: ", err)
		}
		if _, err := db.Exec(clean, "DELETE FROM cascades WHERE name LIKE 'gre-r2-%'"); err != nil {
			t.Error("GRE R2 cascade cleanup: ", err)
		}
		if _, err := db.Exec(clean, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{ready.node, readyPeer.node, legacy.node}); err != nil {
			t.Error("GRE R2 node cleanup: ", err)
		}
		if _, err := db.Exec(clean, "DELETE FROM api_tokens WHERE created_by_admin_id=$1", admin); err != nil {
			t.Error("GRE R2 token cleanup: ", err)
		}
		if _, err := db.Exec(clean, "DELETE FROM admin_users WHERE id=$1", admin); err != nil {
			t.Error("GRE R2 admin cleanup: ", err)
		}
		if _, err := db.Exec(clean, "DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", pki.ca.certPEM); err != nil {
			t.Error("GRE R2 CA cleanup: ", err)
		}
	}()

	cache := miniredis.RunT(t)
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listen.Addr().String()
	_ = listen.Close()
	origin := "http://" + address
	env := map[string]string{
		"ICESLAB_STAND_LISTEN":                address,
		"ICESLAB_STAND_DATABASE_URL":          dsn,
		"ICESLAB_STAND_REDIS_URL":             "redis://" + cache.Addr(),
		"ICESLAB_STAND_JWT_SECRET":            uuid.NewString(),
		"ICESLAB_STAND_PUBLIC_URL":            origin,
		"ICESLAB_STAND_NODE_ENV":              "test",
		"ICESLAB_STAND_PROFILE_CONNECT_PEERS": "",
	}
	cfg, err := settings.APIStandFromEnv(func(key string) (string, bool) { value, ok := env[key]; return value, ok })
	if err != nil {
		t.Fatal("configure API stand: ", err)
	}
	standCtx, stopStand := context.WithCancel(ctx)
	standDone := make(chan error, 1)
	go func() { standDone <- app.RunAPIStand(standCtx, cfg, settings.Notifications{}, "gre-r2-test", log) }()
	t.Cleanup(func() {
		stopStand()
		select {
		case err := <-standDone:
			if err != nil {
				t.Error("stop API stand: ", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("API stand did not stop")
		}
	})
	call := greR2WaitForStand(t, ctx, origin, token)
	transport := fleet.NewUserTransport(fleet.NewNodes(db))
	t.Cleanup(transport.CloseIdleConnections)
	for _, agent := range []*greR2Agent{ready, readyPeer, legacy} {
		health, err := transport.PollHealth(ctx, agent.node)
		if err != nil || health.GRETunnelV1 != agent.gre {
			t.Fatalf("synthetic agent health over mTLS: err=%v greTunnelV1=%v want=%v", err, health.GRETunnelV1, agent.gre)
		}
	}

	for _, node := range []struct {
		name string
		id   uuid.UUID
		want bool
	}{
		{"ready", ready.node, true},
		{"ready-peer", readyPeer.node, true},
		{"legacy", legacy.node, false},
	} {
		t.Run("GET nodes "+node.name, func(t *testing.T) {
			status, body := call(http.MethodGet, "/api/nodes", token, "")
			if status != http.StatusOK {
				t.Fatalf("GET /api/nodes status %d: %s", status, body)
			}
			found, capability := greR2NodeCapability(body, node.id)
			if !found || capability != node.want {
				t.Fatalf("node capability found=%v greTunnelV1=%v want=%v", found, capability, node.want)
			}
			if strings.Contains(string(body), `"greApplyV1":true`) {
				t.Fatal("GRE apply was advertised for a node without renewal support")
			}
			status, body = call(http.MethodGet, "/api/nodes/"+node.id.String(), token, "")
			if status != http.StatusOK {
				t.Fatalf("GET node status %d: %s", status, body)
			}
			found, capability = greR2NodeCapability(body, node.id)
			if !found || capability != node.want {
				t.Fatalf("single-node capability found=%v greTunnelV1=%v want=%v", found, capability, node.want)
			}
		})
	}
	if !ready.verified.Load() || !readyPeer.verified.Load() || !legacy.verified.Load() {
		t.Fatal("node health was not read over verified mTLS")
	}

	greBody := greR2CascadeBody("gre-r2-reject", ready.node, legacy.node, "gre")
	status, body := call(http.MethodPost, "/api/cascades", token, greBody)
	if status != http.StatusConflict || greR2Error(body) != "LINK_UNDERLAY_NOT_ON_NODE" {
		t.Fatalf("GRE missing-capability POST: status=%d error=%q", status, greR2Error(body))
	}
	greR2AssertNoCascadeEffects(t, ctx, db, "gre-r2-reject", []uuid.UUID{ready.node, readyPeer.node, legacy.node})

	// R2 peers advertise only the tunnel. Current admission also requires
	// application and renewal, so the request stops before material allocation.
	greBody = greR2CascadeBody("gre-r2-material-blocked", ready.node, readyPeer.node, "gre")
	status, body = call(http.MethodPost, "/api/cascades", token, greBody)
	if status != http.StatusConflict || greR2Error(body) != "LINK_UNDERLAY_NOT_ON_NODE" {
		t.Fatalf("GRE two tunnel-only peers POST: status=%d error=%q", status, greR2Error(body))
	}
	greR2AssertNoCascadeEffects(t, ctx, db, "gre-r2-material-blocked", []uuid.UUID{ready.node, readyPeer.node, legacy.node})

	directName := "gre-r2-direct-control"
	directBody := greR2CascadeBody(directName, ready.node, readyPeer.node, "direct")
	status, directResponse := call(http.MethodPost, "/api/cascades", token, directBody)
	if status != http.StatusCreated {
		t.Fatalf("Direct control POST: status=%d error=%q", status, greR2Error(directResponse))
	}
	var directResponseFields struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(directResponse, &directResponseFields); err != nil || directResponseFields.ID == "" {
		t.Fatal("Direct response omitted cascade id")
	}
	directID := directResponseFields.ID
	status, awgResponse := call(http.MethodPost, "/api/cascades", token, greR2CascadeBody("gre-r2-awg-control", ready.node, readyPeer.node, "awg"))
	if status != http.StatusCreated {
		t.Fatalf("AWG control POST: status=%d error=%q", status, greR2Error(awgResponse))
	}
	var awgResponseFields struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(awgResponse, &awgResponseFields); err != nil || awgResponseFields.ID == "" {
		t.Fatal("AWG response omitted cascade id")
	}
	awgID := awgResponseFields.ID
	if awgID == directID {
		t.Fatal("Direct and AWG controls must be separate cascades")
	}
	beforeDigest := greR2CascadeDigest(t, ctx, db, directID)
	beforeAWGDigest := greR2CascadeDigest(t, ctx, db, awgID)
	allNodes := []uuid.UUID{ready.node, readyPeer.node, legacy.node}
	beforeJobs := greR2JobCount(t, ctx, db, allNodes)
	status, body = call(http.MethodPut, "/api/cascades/"+directID, token, greR2CascadeBody(directName, ready.node, readyPeer.node, "gre"))
	if status != http.StatusConflict || greR2Error(body) != "LINK_UNDERLAY_NOT_ON_NODE" {
		t.Fatalf("GRE update of Direct cascade: status=%d error=%q", status, greR2Error(body))
	}
	if after := greR2CascadeDigest(t, ctx, db, directID); after != beforeDigest {
		t.Fatal("GRE refusal changed the existing Direct topology")
	}
	if after := greR2CascadeDigest(t, ctx, db, awgID); after != beforeAWGDigest {
		t.Fatal("GRE refusal changed the existing AWG topology")
	}
	if after := greR2JobCount(t, ctx, db, allNodes); after != beforeJobs {
		t.Fatalf("GRE refusal changed sync jobs: before=%d after=%d", beforeJobs, after)
	}
}

type greR2Certificate struct {
	cert    *x509.Certificate
	key     ed25519.PrivateKey
	certPEM string
	keyPEM  string
}

type greR2PKI struct {
	ca    greR2Certificate
	panel greR2Certificate
	agent greR2Certificate
}

type greR2Agent struct {
	node     uuid.UUID
	server   *httptest.Server
	verified atomic.Bool
	gre      bool
}

func (a *greR2Agent) Close() { a.server.Close() }

func greR2NewPKI(t *testing.T) greR2PKI {
	t.Helper()
	ca := greR2IssueCertificate(t, nil, 0)
	return greR2PKI{ca: ca, panel: greR2IssueCertificate(t, &ca, x509.ExtKeyUsageClientAuth), agent: greR2IssueCertificate(t, &ca, x509.ExtKeyUsageServerAuth)}
}

func greR2IssueCertificate(t *testing.T, issuer *greR2Certificate, usage x509.ExtKeyUsage, extra ...x509.ExtKeyUsage) greR2Certificate {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute)
	certificate := &x509.Certificate{SerialNumber: serial, NotBefore: now, NotAfter: now.Add(2 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	parent, signer := certificate, private
	if issuer == nil {
		certificate.IsCA = true
		certificate.KeyUsage |= x509.KeyUsageCertSign
	} else {
		parent, signer = issuer.cert, issuer.key
		certificate.ExtKeyUsage = append([]x509.ExtKeyUsage{usage}, extra...)
		if usage == x509.ExtKeyUsageServerAuth {
			certificate.IPAddresses = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("192.0.2.11"), net.ParseIP("192.0.2.12"), net.ParseIP("192.0.2.13"), net.ParseIP("192.0.2.14"), net.ParseIP("192.0.2.15"), net.ParseIP("192.0.2.16"), net.ParseIP("192.0.2.17")}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, parent, public, signer)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return greR2Certificate{cert: parsed, key: private,
		certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		keyPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))}
}

func greR2AgentServer(t *testing.T, pki greR2PKI, gre bool) *greR2Agent {
	t.Helper()
	agent := &greR2Agent{node: uuid.New(), gre: gre}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "mTLS required", http.StatusUnauthorized)
			return
		}
		agent.verified.Store(true)
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "greTunnelV1": agent.gre, "arch": "amd64", "chainEngine": "singbox",
			"cores": []map[string]any{
				{"name": "xray", "engine": "xray", "version": "26.3.27", "running": true, "installed": true},
				{"name": "singbox", "engine": "singbox", "version": "1.12.0", "running": true, "installed": true},
				{"name": "amneziawg", "engine": "amneziawg", "version": "1.0.0", "running": true, "installed": true},
			},
			"chain": map[string]any{"running": true, "reservedPorts": []any{}},
		})
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	pair, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	return agentWithServer(agent, server)
}

func agentWithServer(agent *greR2Agent, server *httptest.Server) *greR2Agent {
	agent.server = server
	return agent
}

func greR2SeedFixture(t *testing.T, ctx context.Context, db *pgxpool.Pool, pki greR2PKI, agents ...*greR2Agent) (uuid.UUID, string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,$2,$3,$4)`, pki.ca.certPEM, pki.ca.keyPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
		t.Fatal("seed mTLS authority: ", err)
	}
	admin := uuid.New()
	if _, err := db.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", admin, "gre-r2-"+admin.String()); err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		cores := fmt.Sprintf(`{"greTunnelV1":%t,"chainEngine":"singbox","cores":[{"name":"xray","engine":"xray","version":"26.3.27","running":true,"installed":true},{"name":"singbox","engine":"singbox","version":"1.12.0","running":true,"installed":true},{"name":"amneziawg","engine":"amneziawg","version":"1.0.0","running":true,"installed":true}],"arch":"amd64"}`, agent.gre)
		if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,cores,updated_at) VALUES($1,$2,$3,'online',decode(repeat('01',32),'hex'),$4::jsonb,now())`, agent.node, "gre-r2-"+agent.node.String()[:8], agent.server.Listener.Addr().String(), cores); err != nil {
			t.Fatal(err)
		}
	}
	plain := "icp_" + uuid.NewString()
	digest := sha256.Sum256([]byte(plain))
	if _, err := db.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id) VALUES($1,'gre-r2',$2,$3::jsonb,$4::jsonb,$5)`, uuid.New(), hex.EncodeToString(digest[:]), `["*"]`, nil, admin); err != nil {
		t.Fatal(err)
	}
	return admin, plain
}

func greR2DatabaseAllowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && net.ParseIP(u.Hostname()).IsLoopback() && u.Path == "/iceslab_gre_r2_test" && (u.RawQuery == "" || u.RawQuery == "sslmode=disable") && u.Fragment == ""
}

func greR2AssertFresh(t *testing.T, ctx context.Context, db *pgxpool.Pool) {
	t.Helper()
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_gre_r2_test' AND NOT EXISTS(SELECT FROM keygen_ca) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM admin_users) AND NOT EXISTS(SELECT FROM api_tokens)`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("GRE R2 fixture must be a fresh migrated database")
	}
}

func greR2AssertPreBootstrap(t *testing.T, ctx context.Context, db *pgxpool.Pool) {
	t.Helper()
	var safe bool
	if err := db.QueryRow(ctx, `SELECT current_database() = 'iceslab_gre_r2_test'
		AND inet_server_addr() IS NOT NULL
		AND (inet_server_addr() = '127.0.0.1'::inet OR inet_server_addr() = '::1'::inet)
		AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (
			SELECT FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public'
		)`).Scan(&safe); err != nil || !safe {
		t.Fatal("GRE R2 database must be a fresh loopback database before bootstrap")
	}
}

func greR2WaitForStand(t *testing.T, ctx context.Context, origin, token string) func(string, string, string, string) (int, []byte) {
	t.Helper()
	client := &http.Client{Timeout: 4 * time.Second}
	call := func(method, path, bearer, body string) (int, []byte) {
		req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, nil
		}
		defer res.Body.Close()
		bodyBytes, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, bodyBytes
	}
	for {
		if status, _ := call(http.MethodGet, "/-/live", "", ""); status == http.StatusOK {
			return call
		}
		select {
		case <-ctx.Done():
			t.Fatal("API stand did not become live")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func greR2CascadeBody(name string, from, to uuid.UUID, underlay string) string {
	params := fmt.Sprintf(`{"underlay":%q}`, underlay)
	return fmt.Sprintf(`{"name":%q,"enabled":false,"mode":"chain","positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":"vless","linkParams":%s}],"directions":[{"nodeIds":[%q],"linkProtocol":"vless","linkParams":%s}]}`, name, from, params, to, params)
}

func greR2Error(body []byte) string {
	var value struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &value)
	return value.Error
}

func greR2NodeCapability(body []byte, id uuid.UUID) (bool, bool) {
	var root any
	if json.Unmarshal(body, &root) != nil {
		return false, false
	}
	return greR2WalkNode(root, id.String())
}

func greR2WalkNode(value any, id string) (bool, bool) {
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if found, capability := greR2WalkNode(item, id); found {
				return found, capability
			}
		}
	case map[string]any:
		if nodeID, ok := node["id"].(string); ok && nodeID == id {
			return true, greR2FindBool(node, "greTunnelV1")
		}
		for _, item := range node {
			if found, capability := greR2WalkNode(item, id); found {
				return found, capability
			}
		}
	}
	return false, false
}

func greR2FindBool(value any, key string) bool {
	if node, ok := value.(map[string]any); ok {
		if result, ok := node[key].(bool); ok {
			return result
		}
		for _, item := range node {
			if greR2FindBool(item, key) {
				return true
			}
		}
	}
	if list, ok := value.([]any); ok {
		for _, item := range list {
			if greR2FindBool(item, key) {
				return true
			}
		}
	}
	return false
}

func greR2AssertNoCascadeEffects(t *testing.T, ctx context.Context, db *pgxpool.Pool, name string, nodes []uuid.UUID) {
	t.Helper()
	var cascades, jobs int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE name=$1", name).Scan(&cascades); err != nil {
		t.Fatal(err)
	}
	jobs = greR2JobCount(t, ctx, db, nodes)
	if cascades != 0 || jobs != 0 {
		t.Fatalf("GRE refusal left effects: cascades=%d jobs=%d", cascades, jobs)
	}
}

func greR2CascadeDigest(t *testing.T, ctx context.Context, db *pgxpool.Pool, id string) string {
	t.Helper()
	var digest string
	err := db.QueryRow(ctx, `SELECT md5(jsonb_build_object(
		'cascade',(SELECT to_jsonb(c) FROM cascades c WHERE c.id=$1::uuid),
		'positions',COALESCE((SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM cascade_positions p WHERE p.cascade_id=$1::uuid),'[]'::jsonb),
		'directions',COALESCE((SELECT jsonb_agg(to_jsonb(d) ORDER BY d.id) FROM cascade_directions d WHERE d.cascade_id=$1::uuid),'[]'::jsonb),
		'links',COALESCE((SELECT jsonb_agg(to_jsonb(l) ORDER BY l.id) FROM cascade_links l WHERE l.cascade_id=$1::uuid),'[]'::jsonb),
		'tunnels',COALESCE((SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM cascade_tunnels t WHERE t.cascade_id=$1::uuid),'[]'::jsonb)
	)::text)`, id).Scan(&digest)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func greR2JobCount(t *testing.T, ctx context.Context, db *pgxpool.Pool, nodes []uuid.UUID) int {
	t.Helper()
	ids := make([]string, len(nodes))
	for i, id := range nodes {
		ids[i] = id.String()
	}
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[])", ids).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
