package app

import (
	"context"
	"errors"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// A lost response must not advance the receipt or discard the cumulative
// baseline. The first successful sample after the gap includes both intervals.
func TestPollStatsLostResponse(t *testing.T) {
	testStatsDelivery(t, false)
}

func TestPollStatsDeltaDelivery(t *testing.T) {
	testStatsDelivery(t, true)
}

func pollFixtureDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ICESLAB_POLL_LOSS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires fresh migrated iceslab_poll_loss_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_poll_loss_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback database")
	}
	return dsn
}

func newPollFixture(t *testing.T) (context.Context, *pgxpool.Pool, uuid.UUID, uuid.UUID, settings.Sub, settings.Sub) {
	t.Helper()
	dsn := pollFixtureDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	db, err := pgxpool.New(ctx, dsn+"?sslmode=disable")
	if err != nil {
		t.Fatal("open poll fixture")
	}
	t.Cleanup(db.Close)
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
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"node_user_usage_history", "node_usage_history", "node_minute_traffic", "node_user_traffic_snapshot", "panel.node_counter_snapshots", "node_stats_poll_cursors"} {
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
	})
	return ctx, db, id, node, server, client
}

func testStatsDelivery(t *testing.T, delta bool) {
	t.Helper()
	ctx, db, id, node, server, _ := newPollFixture(t)
	var err error
	interruptible, interrupt := context.WithCancel(ctx)
	defer interrupt()
	var calls, confirmations atomic.Int32
	firstDelta, secondDelta := uuid.New(), uuid.New()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delta && r.URL.Path == "/stats" && r.TLS != nil && len(r.TLS.VerifiedChains) > 0 {
			ack := r.Header.Get("X-Iceslab-Stats-Ack")
			if r.Method == "POST" {
				var receipt uuid.UUID
				err := db.QueryRow(ctx, "SELECT observation_id FROM node_stats_poll_cursors WHERE node_id=$1", node).Scan(&receipt)
				if err != nil || ack != fmt.Sprintf("%x", receipt[:]) {
					t.Error("confirmed an uncommitted observation")
				}
				if confirmations.Add(1) == 1 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			i := calls.Add(1)
			expected := "initial"
			if i >= 4 {
				expected = fmt.Sprintf("%x", firstDelta[:])
			}
			if r.Method != "GET" || ack != expected {
				t.Errorf("unexpected delta request at call %d", i)
			}
			if i == 1 {
				panic(http.ErrAbortHandler)
			}
			receipt := firstDelta
			if i == 5 {
				receipt = secondDelta
			}
			w.Header().Set("X-Iceslab-Stats-Id", fmt.Sprintf("%x", receipt[:]))
			_, _ = fmt.Fprintf(w, `{"users":[{"userId":"%s","bytesIn":100,"bytesOut":20,"protocol":"hysteria","engine":"hysteria","cumulative":false}],"uptime":30,"totalBytesIn":100,"totalBytesOut":20,"cores":[{"protocol":"hysteria","engine":"hysteria","bytesIn":100,"bytesOut":20,"cumulative":false}]}`, id)
			return
		}
		if r.Method != "GET" || r.URL.Path != "/stats" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("unexpected poll request")
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		switch n {
		case 2:
			panic(http.ErrAbortHandler)
		case 6:
			w.Header().Set("Content-Length", "1024")
			_, _ = fmt.Fprint(w, `{"users":[`)
			return
		case 7:
			_, _ = fmt.Fprint(w, `{"users":[{"userId":"invalid","bytesIn":100,"bytesOut":20}],"uptime":210,"totalBytesIn":100,"totalBytesOut":20}`)
			return
		case 8:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 9:
			// Cancel only once the authenticated request has reached the agent.
			interrupt()
			return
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
	insertPollFixture(t, ctx, db, id, n)
	r := standScheduleRuntime{pool: db, nodes: fleet.NewNodes(db), meter: statspoll.NewWriter(db), logger: slog.Default(), state: make(map[uuid.UUID]*statspoll.State)}
	slot := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if delta {
		check := func(expected *uuid.UUID, wantUsed int64, wantCalls, wantAcks int32) {
			t.Helper()
			var ok bool
			err := db.QueryRow(ctx, `SELECT observation_id IS NOT DISTINCT FROM $2::uuid
              AND lease_token IS NULL AND lease_until IS NULL
              AND coalesce((SELECT used_traffic_bytes FROM user_traffic WHERE user_id=$3),0)=$4
              AND coalesce((SELECT sum(bytes_in+bytes_out) FROM node_user_usage_history WHERE node_id=$1),0)=$4
              AND coalesce((SELECT sum(upload_bytes+download_bytes) FROM node_usage_history WHERE node_id=$1),0)=$4
              FROM node_stats_poll_cursors WHERE node_id=$1`, node, expected, id, wantUsed).Scan(&ok)
			if err != nil || !ok || confirmations.Load() != wantAcks || calls.Load() != wantCalls {
				t.Fatalf("delta receipt or charge mismatch for %d bytes; calls=%d confirmations=%d err=%v", wantUsed, calls.Load(), confirmations.Load(), err)
			}
		}
		if err := r.pollStats(ctx, n, slot); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
			t.Fatalf("lost delta: %v", err)
		}
		check(nil, 0, 1, 0)
		if _, err := db.Exec(ctx, "ALTER TABLE node_stats_poll_cursors ADD CONSTRAINT reject_delta CHECK (observation_id IS NULL)"); err != nil {
			t.Fatal(err)
		}
		if err := r.pollStats(ctx, n, slot); err == nil {
			t.Fatal("failed commit accepted")
		}
		check(nil, 0, 2, 0)
		if _, err := db.Exec(ctx, "ALTER TABLE node_stats_poll_cursors DROP CONSTRAINT reject_delta"); err != nil {
			t.Fatal(err)
		}
		if err := r.pollStats(ctx, n, slot); err != nil {
			t.Fatal(err)
		}
		check(&firstDelta, 120, 3, 1)
		// A failed POST must not undo billing. A new scheduler still reads
		// the durable receipt, and refuses that same observation as fresh.
		r.state = make(map[uuid.UUID]*statspoll.State)
		next := slot.Add(30 * time.Second)
		if err := r.pollStats(ctx, n, next); !errors.Is(err, fleet.ErrAgentUnconfirmed) {
			t.Fatalf("duplicate delta: %v", err)
		}
		check(&firstDelta, 120, 4, 1)
		if err := r.pollStats(ctx, n, next); err != nil {
			t.Fatal(err)
		}
		if err := r.pollStats(ctx, n, next); err != nil {
			t.Fatal(err)
		}
		check(&secondDelta, 240, 5, 2)
		return
	}
	verify := func(wantSlot time.Time, wantCalls int32, wantBaseline, wantUsed int64) uuid.UUID {
		t.Helper()
		var receipt uuid.UUID
		var scheduled time.Time
		var free bool
		var baseline, used, lifetime, history, hourly int64
		err := db.QueryRow(ctx, `SELECT c.observation_id,c.scheduled_at,c.lease_token IS NULL AND c.lease_until IS NULL,
			s.cum_in+s.cum_out,coalesce(t.used_traffic_bytes,0),coalesce(t.lifetime_traffic_bytes,0),
			coalesce((SELECT sum(bytes_in+bytes_out) FROM node_user_usage_history WHERE node_id=c.node_id AND user_id=s.user_id),0),
			coalesce((SELECT sum(upload_bytes+download_bytes) FROM node_usage_history WHERE node_id=c.node_id),0)
			FROM node_stats_poll_cursors c JOIN node_user_traffic_snapshot s ON s.node_id=c.node_id
			LEFT JOIN user_traffic t ON t.user_id=s.user_id WHERE c.node_id=$1 AND s.user_id=$2 AND s.engine='xray' AND s.protocol='xray'`, node, id).Scan(&receipt, &scheduled, &free, &baseline, &used, &lifetime, &history, &hourly)
		if err != nil || !free || !scheduled.Equal(wantSlot) || calls.Load() != wantCalls || baseline != wantBaseline || used != wantUsed || lifetime != wantUsed || history != wantUsed || hourly != wantUsed {
			t.Fatalf("calls %d, lease released %t, slot %v, baseline %d, used/lifetime/history/hourly %d/%d/%d/%d, error %v", calls.Load(), free, scheduled, baseline, used, lifetime, history, hourly, err)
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

	// Fail at COMMIT, after the receipt and the charge have both been written.
	// Claim and Release only change lease fields and must still succeed.
	if _, err := db.Exec(ctx, `CREATE FUNCTION fail_poll_commit() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NOT EXISTS (
			SELECT FROM node_user_traffic_snapshot s JOIN user_traffic t ON t.user_id=s.user_id
			WHERE s.node_id=NEW.node_id AND s.cum_in+s.cum_out=480
				AND t.used_traffic_bytes=360 AND t.lifetime_traffic_bytes=360
		) THEN
			RAISE EXCEPTION 'missing provisional charge';
		END IF;
		RAISE EXCEPTION 'poll commit probe' USING ERRCODE='P4321';
	END $$;
	CREATE CONSTRAINT TRIGGER fail_poll_commit AFTER UPDATE ON node_stats_poll_cursors
	DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
	WHEN (OLD.observation_id IS DISTINCT FROM NEW.observation_id)
	EXECUTE FUNCTION fail_poll_commit()`); err != nil {
		t.Fatal(err)
	}
	const disarm = `DROP TRIGGER IF EXISTS fail_poll_commit ON node_stats_poll_cursors;
		DROP FUNCTION IF EXISTS fail_poll_commit()`
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := db.Exec(clean, disarm); err != nil {
			t.Error(err)
		}
	}()
	retry := next.Add(30 * time.Second)
	var pgErr *pgconn.PgError
	if err := r.pollStats(ctx, n, retry); !errors.As(err, &pgErr) || pgErr.Code != "P4321" {
		t.Fatalf("expected deferred rejection after applying traffic, got %v", err)
	}
	if verify(next, 4, 360, 240) != last {
		t.Fatal("failed commit replaced receipt")
	}
	if _, err := db.Exec(ctx, disarm); err != nil {
		t.Fatal(err)
	}
	if err := r.pollStats(ctx, n, retry); err != nil {
		t.Fatal(err)
	}
	recovered := verify(retry, 5, 600, 480)
	if recovered == last {
		t.Fatal("retry did not commit a new receipt")
	}
	if err := r.pollStats(ctx, n, retry); err != nil {
		t.Fatal(err)
	}
	if verify(retry, 5, 600, 480) != recovered {
		t.Fatal("replayed retry replaced receipt")
	}

	// Several failed polls in a row must preserve the last committed snapshot.
	// Cancellation also exercises Release with an already cancelled parent.
	for i, probe := range []struct {
		name    string
		ctx     context.Context
		matches func(error) bool
	}{
		{"short body", ctx, func(err error) bool { return errors.Is(err, fleet.ErrAgentUnconfirmed) }},
		{"bad user ID", ctx, func(err error) bool { return err.Error() == "invalid subscriber in node statistics" }},
		{"agent unavailable", ctx, func(err error) bool {
			var refusal *fleet.AgentError
			return errors.As(err, &refusal) && refusal.Status == http.StatusServiceUnavailable
		}},
		{"cancelled", interruptible, func(err error) bool { return errors.Is(err, context.Canceled) }},
	} {
		if err := r.pollStats(probe.ctx, n, retry.Add(time.Duration(i+1)*30*time.Second)); err == nil || !probe.matches(err) {
			t.Fatalf("%s: unexpected poll result %v", probe.name, err)
		}
		if verify(retry, int32(6+i), 600, 480) != recovered {
			t.Fatalf("%s: replaced receipt", probe.name)
		}
	}
	if interruptible.Err() != context.Canceled {
		t.Fatal("cancellation probe did not run")
	}
	resumed := retry.Add(150 * time.Second)
	if err := r.pollStats(ctx, n, resumed); err != nil {
		t.Fatal(err)
	}
	if verify(resumed, 10, 1200, 1080) == recovered {
		t.Fatal("recovery after consecutive failures reused receipt")
	}
}

func insertPollFixture(t *testing.T, ctx context.Context, db *pgxpool.Pool, id uuid.UUID, n fleet.PollNode) {
	t.Helper()
	if _, err := db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,$4,now())", n.ID, n.ID.String(), n.Address, []byte("test")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$3,$3,$3,$3,$3,$3,$1,now())", id, id.String()[:16], id.String()); err != nil {
		t.Fatal(err)
	}
}
