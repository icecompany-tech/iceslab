package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestNativeGRERecoveryRiverPostgres(t *testing.T) {
	const db = "iceslab_nativegre_river_test"
	dsn := os.Getenv("ICESLAB_NATIVEGRE_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+db || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected the dedicated NativeGRE River database on IPv4 loopback")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != db || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a direct loopback PostgreSQL connection")
	}
	// The scheduler uses its regular pool. Give the recovery worker one
	// connection to prove its mTLS lookup reuses the lock session.
	workerPool, err := pgxpool.NewWithConfig(ctx, func() *pgxpool.Config {
		single := cfg.Copy()
		single.MaxConns = 1
		return single
	}())
	if err != nil {
		t.Fatal("open native GRE worker fixture")
	}
	defer workerPool.Close()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open native GRE scheduler fixture")
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL AND to_regclass('public.nodes') IS NULL`, db).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a previously initialized or non-loopback database")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations")), logger); err != nil {
		t.Fatal(err)
	}

	serve, client := deviceTestCredentials(t)
	tlsConfig, err := mtls.Server(serve.CertFile, serve.KeyFile, serve.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	id := func(n byte) uuid.UUID { return uuid.UUID{15: n} }
	var received []wire.NativeGREFence
	var mutex sync.Mutex
	startAgent := func(side wire.NativeGRESide, node uuid.UUID) *httptest.Server {
		t.Helper()
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var f wire.NativeGREFence
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
				r.URL.Path != wire.NativeGRERevokePath || json.NewDecoder(r.Body).Decode(&f) != nil ||
				f.Side != side || f.NodeID != node || f.Generation != id(10) || f.Revision != "1" {
				t.Error("native GRE worker sent an unexpected or unauthenticated request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mutex.Lock()
			received = append(received, f)
			mutex.Unlock()
			if err := json.NewEncoder(w).Encode(f); err != nil {
				t.Error(err)
			}
		}))
		s.TLS = tlsConfig.Clone()
		s.StartTLS()
		t.Cleanup(s.Close)
		return s
	}
	entry, exit := startAgent(wire.NativeGREEntry, id(1)), startAgent(wire.NativeGREExit, id(2))
	readPEM := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
		VALUES (1,$1,'unused test CA key',$2,$3)`, readPEM(client.CAFile), readPEM(client.CertFile), readPEM(client.KeyFile))
	for i, s := range []*httptest.Server{entry, exit} {
		exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
			VALUES($1,$2,$3,'online',decode('00','hex'),now())`, id(byte(i+1)), s.Listener.Addr().String(), s.Listener.Addr().String())
	}
	store := nativegre.NewPostgresStore(workerPool)
	// This active unexpired link has an AWG binding but no corresponding
	// device receipt. Startup must withdraw it without touching link 5.
	peer := awgdevices.Identity{OwnerID: id(21), DeviceID: id(22), ProfileID: id(23)}
	peerID, err := peerLink(peer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		link   uuid.UUID
		expiry time.Time
		status nativegre.Status
	}{
		{id(3), now.Add(-2 * time.Second), nativegre.Applying},
		{id(4), now.Add(-time.Second), nativegre.Active},
		{id(5), now.Add(time.Minute), nativegre.Active},
		{peerID, now.Add(26 * time.Second), nativegre.Active},
	} {
		p := wire.NativeGREPlan{PairID: id(9), LinkID: tc.link, AttemptID: id(8), Revision: "1",
			IssuedAt: tc.expiry.Add(-30 * time.Second), ValidUntil: tc.expiry}
		p.Entry.NodeID, p.Entry.Generation, p.Exit.NodeID, p.Exit.Generation = id(1), id(10), id(2), id(10)
		if tc.link == peerID {
			p.Policies = []wire.NativeGREPolicy{{Source: netip.MustParsePrefix("10.66.66.2/32"), SNAT: netip.MustParseAddr("10.77.0.11"), EntryTable: 1001, EntryPriority: 2001, ExitTable: 1002, ExitPriority: 2002}}
		}
		digest, err := p.Digest()
		if err != nil {
			t.Fatal(err)
		}
		r := nativegre.Record{Plan: p, PlanSHA256: digest, Status: nativegre.Applying}
		if err := store.WithLink(ctx, p.LinkID, func(j nativegre.Journal) error {
			if err := j.Save(ctx, r); err != nil {
				return err
			}
			if tc.status == nativegre.Active {
				r.Status = nativegre.Active
				return j.Save(ctx, r)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	proof, err := json.Marshal(nativegre.AWGBinding{
		Revision: "1", OwnerID: peer.OwnerID, DeviceID: peer.DeviceID, ProfileID: peer.ProfileID,
		BindingID: id(24), DeviceRevision: 1, DeliveryRevision: 1, ProductID: id(25), LeaseID: id(26), LeaseVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO panel.native_gre_awg(link_id,revision,proof) VALUES($1,1,$2)", peerID, proof)
	workers := river.NewWorkers()
	queues := map[string]river.QueueConfig{}
	periodic := registerNativeGRERecoveryWorker(workerPool, workers, queues)
	verifyPeers := registerAWGPeerWorker(workerPool, workers, queues)
	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: schema.StandSchedulerSchema, Workers: workers, Queues: queues, Logger: logger,
		PeriodicJobs: []*river.PeriodicJob{periodic, verifyPeers},
	})
	if err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := riverClient.Subscribe(river.EventKindJobCompleted, river.EventKindJobFailed)
	defer unsubscribe()
	if err := riverClient.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := riverClient.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	}()
	waiting := map[string]bool{nativeGRERecoveryQueue: true, awgPeerQueue: true}
	for len(waiting) != 0 {
		select {
		case ev := <-events:
			if ev == nil || ev.Kind != river.EventKindJobCompleted || ev.Job == nil {
				t.Fatal("startup worker failed")
			}
			delete(waiting, ev.Job.Kind)
		case <-ctx.Done():
			t.Fatal("startup recovery did not run")
		}
	}
	if !time.Now().Before(now.Add(26 * time.Second)) {
		t.Fatal("AWG proof test reached ordinary expiry")
	}
	for _, tc := range []struct {
		link uuid.UUID
		want nativegre.Status
	}{{id(3), nativegre.Revoked}, {id(4), nativegre.Revoked}, {id(5), nativegre.Active}, {peerID, nativegre.Revoked}} {
		var status string
		if err := pool.QueryRow(ctx, "SELECT status FROM panel.native_gre_journal WHERE link_id=$1", tc.link).Scan(&status); err != nil || status != string(tc.want) {
			t.Fatalf("unexpected recovery state %q, want %s: %v", status, tc.want, err)
		}
	}
	mutex.Lock()
	defer mutex.Unlock()
	got := make([]uuid.UUID, 0, len(received))
	var sides []wire.NativeGRESide
	for _, f := range received {
		if f.LinkID == peerID {
			sides = append(sides, f.Side)
			continue
		}
		got = append(got, f.LinkID)
	}
	if !reflect.DeepEqual(sides, []wire.NativeGRESide{wire.NativeGREEntry, wire.NativeGREExit}) {
		t.Fatal("AWG startup sweep did not withdraw entry then exit exactly once")
	}
	if !reflect.DeepEqual(got, []uuid.UUID{id(3), id(3), id(4), id(4)}) {
		t.Fatalf("mTLS withdrawals did not cover exactly the two recoverable links: %v", got)
	}
}
