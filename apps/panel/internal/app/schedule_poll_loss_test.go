package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
)

// A lost response must not advance the receipt or discard the cumulative
// baseline. The first successful sample after the gap includes both intervals.
func TestPollStatsLostResponse(t *testing.T) {
	dsn := os.Getenv("ICESLAB_POLL_LOSS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires fresh migrated iceslab_poll_loss_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_poll_loss_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn+"?sslmode=disable")
	if err != nil {
		t.Fatal("open poll fixture")
	}
	defer db.Close()
	var fresh bool
	if err := db.QueryRow(ctx, "SELECT current_database()='iceslab_poll_loss_test' AND NOT EXISTS(SELECT FROM keygen_ca) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM users)").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected a fresh poll fixture")
	}

	server, client := deviceTestCredentials(t)
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read test certificate material")
		}
		return string(data)
	}
	ca := read(client.CAFile)
	if _, err = db.Exec(ctx, "INSERT INTO keygen_ca(id, cert_pem, private_key_pem, panel_client_cert_pem, panel_client_key_pem) VALUES(1,$1,'unused',$2,$3)", ca, read(client.CertFile), read(client.KeyFile)); err != nil {
		t.Fatal("insert test CA")
	}
	id, node := uuid.New(), uuid.New()
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"node_user_usage_history", "node_usage_history", "node_minute_traffic", "node_user_traffic_snapshot", "node_stats_poll_cursors"} {
			if _, err := db.Exec(clean, "DELETE FROM "+table+" WHERE node_id=$1", node); err != nil {
				t.Error(err)
			}
		}
		if _, err := db.Exec(clean, "DELETE FROM users WHERE id=$1", id); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(clean, "DELETE FROM nodes WHERE id=$1", node); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(clean, "DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", ca); err != nil {
			t.Error("remove test CA")
		}
	}()
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/stats" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("unexpected poll request")
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		if n == 2 {
			panic(http.ErrAbortHandler)
		}
		_, _ = fmt.Fprintf(w, `{"users":[{"userId":"%s","bytesIn":%d,"bytesOut":%d,"protocol":"xray","engine":"xray","cumulative":true}],"uptime":%d,"totalBytesIn":%d,"totalBytesOut":%d,"cumulative":true}`, id, 100*n, 20*n, 30*n, 100*n, 20*n)
	}))
	srv.TLS, err = mtls.Server(server.CertFile, server.KeyFile, server.CAFile)
	if err != nil {
		t.Fatal("setup mTLS")
	}
	srv.StartTLS()
	defer srv.Close()
	n := fleet.PollNode{ID: node, Address: srv.Listener.Addr().String(), ConsumptionMultiplierTenths: 10}
	if _, err = db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,$4,now())", node, node.String(), n.Address, []byte("test")); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$3,$3,$3,$3,$3,$3,$1,now())", id, id.String()[:16], id.String()); err != nil {
		t.Fatal(err)
	}
	r := standScheduleRuntime{pool: db, nodes: fleet.NewNodes(db), meter: statspoll.NewWriter(db), logger: slog.Default(), state: make(map[uuid.UUID]*statspoll.State)}
	slot := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	verify := func(wantSlot time.Time, wantCalls int32, wantBaseline, wantUsed int64) uuid.UUID {
		t.Helper()
		var receipt uuid.UUID
		var scheduled time.Time
		var free bool
		var baseline, used, lifetime, history int64
		err := db.QueryRow(ctx, `SELECT c.observation_id,c.scheduled_at,c.lease_token IS NULL AND c.lease_until IS NULL,
			s.cum_in+s.cum_out,coalesce(t.used_traffic_bytes,0),coalesce(t.lifetime_traffic_bytes,0),
			coalesce((SELECT sum(bytes_in+bytes_out) FROM node_user_usage_history WHERE node_id=c.node_id AND user_id=s.user_id),0)
			FROM node_stats_poll_cursors c JOIN node_user_traffic_snapshot s ON s.node_id=c.node_id
			LEFT JOIN user_traffic t ON t.user_id=s.user_id WHERE c.node_id=$1 AND s.user_id=$2 AND s.engine='xray' AND s.protocol='xray'`, node, id).Scan(&receipt, &scheduled, &free, &baseline, &used, &lifetime, &history)
		if err != nil || !free || !scheduled.Equal(wantSlot) || calls.Load() != wantCalls || baseline != wantBaseline || used != wantUsed || lifetime != wantUsed || history != wantUsed {
			t.Fatalf("calls %d, lease released %t, slot %v, baseline %d, used/lifetime/history %d/%d/%d, error %v", calls.Load(), free, scheduled, baseline, used, lifetime, history, err)
		}
		return receipt
	}
	if err := r.pollStats(ctx, n, slot); err != nil {
		t.Fatal(err)
	}
	first := verify(slot, 1, 120, 0)
	if err := r.pollStats(ctx, n, slot.Add(30*time.Second)); err == nil {
		t.Fatal("lost response accepted")
	}
	if verify(slot, 2, 120, 0) != first {
		t.Fatal("lost response replaced receipt")
	}
	next := slot.Add(time.Minute)
	if err := r.pollStats(ctx, n, next); err != nil {
		t.Fatal(err)
	}
	last := verify(next, 3, 360, 240)
	if last == first {
		t.Fatal("recovery did not advance receipt")
	}
	if err := r.pollStats(ctx, n, next); err != nil {
		t.Fatal(err)
	}
	if verify(next, 3, 360, 240) != last {
		t.Fatal("duplicate poll replaced receipt")
	}
}
