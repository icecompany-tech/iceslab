package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func awgRiverDB(t *testing.T, ctx context.Context, logger *slog.Logger) *pgxpool.Pool {
	t.Helper()
	const database = "iceslab_awg_river_test"
	dsn := os.Getenv("ICESLAB_AWG_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an empty loopback iceslab_awg_river_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/"+database || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		t.Fatal("unsafe AWG scheduler DSN")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != database {
		t.Fatal("unexpected database configuration")
	}
	for _, alt := range cfg.ConnConfig.Fallbacks {
		if alt.Host != "127.0.0.1" {
			t.Fatal("nonlocal database fallback")
		}
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open AWG test database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
        AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
        AND to_regnamespace('panel') IS NULL AND NOT EXISTS (SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)`, database).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing a nonempty or foreign scheduler database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap scheduler database")
	}
	return pool
}

// No direct Work call or manual enqueue. River must issue the withdrawal on
// startup and resend precisely the same revision after lost acknowledgement.
func TestScheduledAWGRecoveryPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	logger := slog.New(slog.DiscardHandler)
	pool := awgRiverDB(t, ctx, logger)
	node, profile, binding, owner := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	srvCert, clientCert := deviceTestCredentials(t)
	var calls atomic.Int32
	var attempts [3]atomic.Int64
	const privateMarker = "test-only-agent-body"
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.AWGDevicesPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 8192))
		var request wire.AWGDeviceSnapshot
		if err != nil || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
			json.Unmarshal(raw, &request) != nil || request.Validate() != nil || request.UserID != owner.String() ||
			request.ProfileID != profile.String() || request.BindingID != binding.String() || request.Version != 8 || len(request.Devices) != 0 {
			t.Error("invalid withdrawal from scheduler")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Capture the command's actual River job while its handler is still
		// waiting for our response. A later timer tick may complete as a no-op.
		var jobID int64
		err = pool.QueryRow(r.Context(), "SELECT coalesce((SELECT id FROM panel_scheduler.river_job WHERE kind=$1 AND state='running'),0)", awgDevicesQueue).Scan(&jobID)
		call := calls.Add(1)
		if err != nil || jobID <= 0 || call > int32(len(attempts)) {
			t.Error("withdrawal does not have one running scheduler job")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		attempts[call-1].Store(jobID)
		if call <= 2 {
			http.Error(w, privateMarker, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(wire.AWGDeviceSnapshotACK{OK: true, UserID: request.UserID, ProfileID: request.ProfileID,
			BindingID: request.BindingID, Version: request.Version, Digest: wire.AWGDeviceSnapshotDigest(raw)}); err != nil {
			t.Error("write withdrawal receipt")
		}
	}))
	cfg, err := mtls.Server(srvCert.CertFile, srvCert.KeyFile, srvCert.CAFile)
	if err != nil {
		t.Fatal("create agent TLS configuration")
	}
	server.TLS = cfg
	server.StartTLS()
	defer server.Close()
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read synthetic certificate material")
		}
		return string(b)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal("seed AWG scheduler test")
		}
	}
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", read(clientCert.CAFile), read(clientCert.CertFile), read(clientCert.KeyFile))
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
        VALUES($1,'local-awg',$2,'online','fixture',now(),now())`, node, server.Listener.Addr().String())
	// An active row from the previous migration has no roster proof.
	exec(`INSERT INTO panel.awg_deliveries(binding_id,owner_id,node_id,profile_id,revision,phase)
        VALUES($1,$2,$3,$4,7,'active')`, binding, owner, node, profile)
	run := func(expected string, count int32) {
		client, err := scheduleClient(pool, logger, &standScheduleRuntime{pool: pool, logger: logger})
		if err != nil {
			t.Fatal("initialize schedule client")
		}
		if err = client.Start(ctx); err != nil {
			t.Fatal("start River scheduler")
		}
		defer func() {
			stop, c := context.WithTimeout(context.Background(), 8*time.Second)
			defer c()
			if err := client.StopAndCancel(stop); err != nil {
				t.Error("stop River scheduler")
			}
		}()
		deadline := time.NewTimer(52 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				t.Fatal("scheduler cancelled")
			case <-deadline.C:
				t.Fatalf("no terminal AWG scheduler job, calls=%d", calls.Load())
			case <-tick.C:
				// A completed no-op tick can coexist with the next running
				// job. Do not pair an older terminal snapshot with a later
				// callback count or treat a running withdrawal as finished.
				before := calls.Load()
				if before < count {
					continue
				}
				if before > count {
					t.Fatalf("extra withdrawal commands: %d", before)
				}
				ids := make([]int64, count)
				for i := range ids {
					ids[i] = attempts[i].Load()
				}
				if ids[count-1] == 0 {
					continue
				}
				var running bool
				var discarded int32
				var phase, jobErrors string
				var outcomes []string
				var revision int64
				err := pool.QueryRow(ctx, `SELECT
                    (SELECT count(*) FROM panel_scheduler.river_job WHERE kind=$1 AND state='discarded'),
                    (SELECT coalesce(string_agg(errors::text,''),'') FROM panel_scheduler.river_job WHERE kind=$1),
                    ARRAY(SELECT j.state::text FROM unnest($2::bigint[]) WITH ORDINALITY AS a(id,n)
                          JOIN panel_scheduler.river_job j ON j.id=a.id AND j.kind=$1 ORDER BY a.n),
                    d.phase,d.revision,
                    EXISTS (SELECT FROM panel_scheduler.river_job WHERE kind=$1 AND state='running')
                    FROM panel.awg_deliveries d WHERE d.binding_id=$3 AND d.owner_id=$4`, awgDevicesQueue, ids, binding, owner).Scan(&discarded, &jobErrors, &outcomes, &phase, &revision, &running)
				if err != nil {
					t.Fatal("read scheduler outcomes")
				}
				if running || before != calls.Load() {
					continue
				}
				if len(outcomes) != len(ids) {
					t.Fatal("missing delivery job history")
				}
				for i, state := range outcomes {
					want := "discarded"
					if i == len(ids)-1 {
						want = expected
					}
					if state != want || i > 0 && ids[i] <= ids[i-1] {
						t.Fatalf("command %d did not finish in its own expected job, state=%s", i+1, state)
					}
				}
				wantPhase := "withdrawing"
				if expected == "completed" {
					wantPhase = "withdrawn"
				}
				if discarded != min(count, 2) || phase != wantPhase || revision != 8 {
					t.Fatalf("AWG receipt mismatch, discarded=%d calls=%d phase=%s revision=%d", discarded, before, phase, revision)
				}
				if strings.Contains(jobErrors, privateMarker) || strings.Contains(jobErrors, owner.String()) || strings.Contains(jobErrors, server.Listener.Addr().String()) {
					t.Fatal("private data in scheduler errors")
				}
				return
			}
		}
	}
	run("discarded", 1)
	exec("UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1", binding)
	run("completed", 3)
}
