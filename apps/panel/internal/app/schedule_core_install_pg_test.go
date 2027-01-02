package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

type coreInstallOnlyRuntime struct{ runtime *standScheduleRuntime }

func (r coreInstallOnlyRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	return r.runtime.Run(ctx, name, slot)
}
func TestScheduledCoreInstallPostgres(t *testing.T) {
	const database = "iceslab_core_install_test"
	dsn := os.Getenv("ICESLAB_CORE_INSTALL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback PostgreSQL 16 core-install database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/"+database || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("requires the dedicated loopback core-install database without query")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("unexpected core-install database configuration")
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open core-install database")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL AND to_regnamespace('panel_scheduler') IS NULL
		AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a nonempty or foreign core-install database")
	}
	logger := slog.New(slog.DiscardHandler)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap core-install database")
	}

	serverCert, clientCert := deviceTestCredentials(t)
	readPEM := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal("read synthetic certificate material")
		}
		return string(data)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
		VALUES(1,$1,'fixture',$2,$3)`, readPEM(clientCert.CAFile), readPEM(clientCert.CertFile), readPEM(clientCert.KeyFile)); err != nil {
		t.Fatal("seed mTLS authority")
	}

	const (
		nodeA = "00000000-0000-4000-8000-000000000201"
		nodeB = "00000000-0000-4000-8000-000000000202"
	)
	idA, idB := uuid.MustParse("00000000-0000-4000-8000-000000000211"), uuid.MustParse("00000000-0000-4000-8000-000000000212")
	nodeAID, nodeBID := uuid.MustParse(nodeA), uuid.MustParse(nodeB)
	var getA, getB atomic.Int32
	var puts atomic.Int32
	var mu sync.Mutex
	responses := map[string]fleet.CoreInstallation{}
	servers := make([]*httptest.Server, 0, 2)
	startAgent := func(node string, id uuid.UUID) *httptest.Server {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			validPath := strings.HasPrefix(r.URL.Path, "/core-installations/") && len(path.Base(r.URL.Path)) == 36
			if node == nodeA {
				validPath = validPath && r.URL.Path == "/core-installations/"+id.String()
			}
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || !validPath || r.Method == http.MethodPut {
				puts.Add(1)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var attempt int32
			if node == nodeA {
				attempt = getA.Add(1)
				if attempt == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"INSTALL_NOT_FOUND"}`)
				return
			}
			getB.Add(1)
			mu.Lock()
			response, ok := responses[path.Base(r.URL.Path)]
			mu.Unlock()
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"INSTALL_NOT_FOUND"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
		}))
		cfg, err := mtls.Server(serverCert.CertFile, serverCert.KeyFile, serverCert.CAFile)
		if err != nil {
			t.Fatal("create synthetic agent TLS configuration")
		}
		s.TLS = cfg
		s.StartTLS()
		servers = append(servers, s)
		return s
	}
	serverA, serverB := startAgent(nodeA, idA), startAgent(nodeB, idB)
	defer func() {
		for _, server := range servers {
			server.Close()
		}
	}()
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'core-install-a',$2,'online','fixture',now(),now()),
		      ($3,'core-install-b',$4,'online','fixture',now(),now())`, nodeAID, serverA.Listener.Addr().String(), nodeBID, serverB.Listener.Addr().String()); err != nil {
		t.Fatal("seed core-install nodes")
	}

	now := time.Now().UTC().Truncate(time.Second)
	ticketA := coreInstallTicket(t, idA, nodeAID, "xray", now)
	ticketB := coreInstallTicket(t, idB, nodeBID, "amneziawg", now)
	if _, err := pool.Exec(ctx, `INSERT INTO node_core_installations(id,node_id,operator_id,engine,intent,ticket,expires_at,status,accepted,reachable)
		VALUES($1,$2,$3,'xray','{"engine":"xray"}'::jsonb,$4,$5,'running',true,true),
		      ($6,$7,$3,'amneziawg','{"engine":"amneziawg"}'::jsonb,$8,$5,'running',true,true)`, idA, nodeAID, uuid.New(), ticketA, now.Add(15*time.Minute), idB, nodeBID, ticketB); err != nil {
		t.Fatal("seed core-install operations")
	}
	mu.Lock()
	responses[idB.String()] = fleet.CoreInstallation{ID: idB.String(), Engine: "amneziawg", Status: coreinstall.Succeeded, Version: "3.1.9", ToolsVersion: "3.1.8"}
	mu.Unlock()

	runtime := &standScheduleRuntime{pool: pool, nodes: fleet.NewNodes(pool), logger: logger, coreInst: coreinstall.NewStore(pool)}
	client, err := scheduleClient(pool, logger, coreInstallOnlyRuntime{runtime: runtime})
	if err != nil {
		t.Fatal("initialize core-install scheduler")
	}
	if err := client.Start(ctx); err != nil {
		t.Fatal("start core-install scheduler")
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := client.StopAndCancel(stop); err != nil {
			t.Error("stop core-install scheduler")
		}
	}()

	base := now.UTC().Truncate(time.Minute).Add(-5 * time.Minute)
	insertAndWait := func(slot time.Time) {
		job, err := client.Insert(ctx, scheduledOperation{Name: "reconcile-core-installations", ScheduledAt: slot}, &river.InsertOpts{Queue: scheduleQueue, ScheduledAt: slot})
		if err != nil {
			t.Fatal("enqueue core-install schedule job")
		}
		if job == nil || job.Job == nil || job.UniqueSkippedAsDuplicate {
			t.Fatal("core-install schedule job was not inserted")
		}
		waitCoreInstallRiverJob(t, ctx, pool, job.Job.ID, slot)
	}
	insertAndWait(base)
	assertCoreInstallRow(t, ctx, pool, idA, coreinstall.Running, "NODE_UNREACHABLE")
	assertCoreInstallRow(t, ctx, pool, idB, coreinstall.Failed, "VERSION_NOT_CONFIRMED")
	assertCoreInstallNotPolledAgain(t, ctx, runtime.coreInst, idB)
	insertAndWait(base.Add(time.Minute))
	assertCoreInstallRow(t, ctx, pool, idA, coreinstall.Running, "INSTALL_STATUS_LOST")
	insertAndWait(base.Add(2 * time.Minute))
	assertCoreInstallRow(t, ctx, pool, idA, coreinstall.Interrupted, "INSTALL_STATUS_LOST")
	assertCoreInstallNotPolledAgain(t, ctx, runtime.coreInst, idA)

	freshB := uuid.New()
	freshTicketB := coreInstallTicket(t, freshB, nodeBID, "amneziawg", now)
	if _, err := pool.Exec(ctx, `INSERT INTO node_core_installations(id,node_id,operator_id,engine,intent,ticket,expires_at,status,accepted,reachable)
		VALUES($1,$2,$3,'amneziawg','{"engine":"amneziawg"}'::jsonb,$4,$5,'running',true,true)`, freshB, nodeBID, uuid.New(), freshTicketB, now.Add(15*time.Minute)); err != nil {
		t.Fatal("seed fresh AWG core-install operation")
	}
	mu.Lock()
	responses[freshB.String()] = fleet.CoreInstallation{ID: freshB.String(), Engine: "amneziawg", Status: coreinstall.Succeeded, Version: "3.1.9", ToolsVersion: "3.1.7"}
	mu.Unlock()
	insertAndWait(base.Add(3 * time.Minute))
	assertCoreInstallRow(t, ctx, pool, freshB, coreinstall.Succeeded, "")
	assertCoreInstallNotPolledAgain(t, ctx, runtime.coreInst, freshB)
	var bStatus, bVersion, bTools string
	var bAccepted, bReachable, bReachableSet bool
	if err := pool.QueryRow(ctx, `SELECT status,version,tools_version,accepted,reachable IS NOT NULL,coalesce(reachable,false)
		FROM node_core_installations WHERE id=$1`, freshB).Scan(&bStatus, &bVersion, &bTools, &bAccepted, &bReachableSet, &bReachable); err != nil || bStatus != coreinstall.Succeeded || bVersion != "3.1.9" || bTools != "3.1.7" || !bAccepted || !bReachableSet || !bReachable {
		t.Fatal("succeeded AWG core-install state was not exact")
	}
	if puts.Load() != 0 || getA.Load() != 3 || getB.Load() != 2 {
		t.Fatalf("unexpected agent calls: getsA=%d getsB=%d puts=%d", getA.Load(), getB.Load(), puts.Load())
	}
	active, err := runtime.coreInst.ListActive(ctx, 32)
	if err != nil || len(active) != 0 {
		t.Fatal("completed core-install operations returned from active polling")
	}
}
func coreInstallTicket(t *testing.T, id, node uuid.UUID, engine string, now time.Time) string {
	t.Helper()
	body := map[string]any{
		"purpose": "iceslab.core-install.v1", "id": id, "nodeId": node, "engine": engine, "arch": "amd64",
		"issuedAt": now.Add(-time.Minute), "expiresAt": now.Add(15 * time.Minute),
	}
	if engine == "xray" {
		body["coreVersions"] = map[string]any{"xray": map[string]any{
			"catalog": true, "version": "26.3.27", "tag": "v26.3.27", "repo": "owner/repo",
			"assets": map[string]any{"amd64": map[string]any{"file": "Xray-linux-64.zip", "url": "https://github.com/owner/repo/releases/download/v26.3.27/Xray-linux-64.zip", "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}},
		}}
	} else {
		body["recipe"] = map[string]any{
			"engine": "amneziawg", "moduleTag": "v3.1.9", "moduleCommit": strings.Repeat("a", 40),
			"toolsTag": "v3.1.7", "toolsCommit": strings.Repeat("b", 40),
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal("encode core-install ticket")
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func waitCoreInstallRiverJob(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64, slot time.Time) {
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	for {
		var state, queue, kind string
		var attempt int
		var rawArgs []byte
		var errorCount int
		var finalized bool
		if err := pool.QueryRow(ctx, `SELECT state::text,attempt,queue,kind,args,coalesce(cardinality(errors),0),finalized_at IS NOT NULL
			FROM panel_scheduler.river_job WHERE id=$1`, id).Scan(&state, &attempt, &queue, &kind, &rawArgs, &errorCount, &finalized); err != nil {
			t.Fatal("read core-install River job")
		}
		switch state {
		case "completed":
			var args scheduledOperation
			if attempt != 1 || queue != scheduleQueue || kind != "scheduled_operation" || errorCount != 0 || !finalized || json.Unmarshal(rawArgs, &args) != nil || args.Name != "reconcile-core-installations" || !args.ScheduledAt.Equal(slot) {
				t.Fatal("core-install River job metadata was not exact")
			}
			return
		case "failed", "discarded", "cancelled", "retryable":
			t.Fatal("core-install River job did not complete")
		}
		select {
		case <-ctx.Done():
			t.Fatal("core-install scheduler context cancelled")
		case <-deadline.C:
			t.Fatal("core-install River job did not complete")
		case <-tick.C:
		}
	}
}
func assertCoreInstallRow(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, status, code string) {
	var gotStatus, gotCode string
	var accepted, reachable, reachableSet bool
	if err := pool.QueryRow(ctx, `SELECT status,coalesce(code,''),accepted,reachable IS NOT NULL,coalesce(reachable,false) FROM node_core_installations WHERE id=$1`, id).Scan(&gotStatus, &gotCode, &accepted, &reachableSet, &reachable); err != nil {
		t.Fatal("read core-install durable state")
	}
	wantReachable := code != "NODE_UNREACHABLE"
	if gotStatus != status || gotCode != code || !accepted || !reachableSet || reachable != wantReachable {
		t.Fatal("unexpected core-install durable state")
	}
}

func assertCoreInstallNotPolledAgain(t *testing.T, ctx context.Context, store *coreinstall.Store, id uuid.UUID) {
	rows, err := store.ListActive(ctx, 32)
	if err != nil {
		t.Fatal("list active core-install operations")
	}
	for _, row := range rows {
		if row.ID == id.String() {
			t.Fatal("terminal core-install operation returned from active polling")
		}
	}
}
