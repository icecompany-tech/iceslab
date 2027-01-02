package app

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// Run both scheduler generations' public state and River delivery in an
// isolated database with an authenticated synthetic stats source.
func TestQuotaCutoverLegacyDailyResetAndStatsACK(t *testing.T) {
	dsn := os.Getenv("ICESLAB_QUOTA_CUTOVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires fresh loopback iceslab_poll_loss_test via ICESLAB_QUOTA_CUTOVER_TEST_DATABASE_URL")
	}
	t.Setenv("ICESLAB_POLL_LOSS_TEST_DATABASE_URL", dsn)
	dsn = pollFixtureDSN(t) + "?sslmode=disable"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pre, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open cutover fixture")
	}
	var fresh bool
	err = pre.QueryRow(t.Context(), "SELECT current_database()='iceslab_poll_loss_test' AND to_regclass('public.users') IS NULL").Scan(&fresh)
	pre.Close()
	if err != nil || !fresh {
		t.Fatal("expected an empty cutover database")
	}
	if err := schema.BootstrapStand(t.Context(), dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal("bootstrap cutover fixture", err)
	}
	ctx, pool, user, node, server, _ := newPollFixture(t)
	slot := time.Date(2026, 12, 14, 0, 5, 0, 0, time.UTC)
	legacyReset := slot.Add(time.Second)
	firstStatsSlot := slot.Add(30 * time.Second)
	nextStatsSlot := firstStatsSlot.Add(30 * time.Second)
	observations := [2]uuid.UUID{uuid.New(), uuid.New()}
	traffic := [2]int64{41, 13}
	ackOf := func(id uuid.UUID) string { return hex.EncodeToString(id[:]) }
	var gets, posts atomic.Int32
	agent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/stats" || req.TLS == nil || len(req.TLS.VerifiedChains) == 0 {
			t.Error("expected authenticated fixture stats request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ack := req.Header.Get("X-Iceslab-Stats-Ack")
		switch req.Method {
		case http.MethodGet:
			index := int(gets.Add(1)) - 1
			expected := "initial"
			if index == 1 {
				expected = ackOf(observations[0])
			}
			if index >= len(observations) || ack != expected {
				t.Errorf("unexpected ACK at GET %d", index+1)
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.Header().Set("X-Iceslab-Stats-Id", ackOf(observations[index]))
			n := traffic[index]
			delta := false
			sample := fleet.PollStats{
				Uptime: 60 + int64(index)*30, TotalBytesIn: n,
				Users: []fleet.PollUserStats{{UserID: user.String(), Protocol: "hysteria", Engine: "hysteria", BytesIn: n, Cumulative: &delta}},
				Cores: []fleet.PollCoreTotal{{Protocol: "hysteria", Engine: "hysteria", BytesIn: n}},
			}
			if err := json.NewEncoder(w).Encode(sample); err != nil {
				t.Error("write fixture stats")
			}
		case http.MethodPost:
			index := int(posts.Add(1)) - 1
			var committed uuid.UUID
			err := pool.QueryRow(req.Context(), "SELECT observation_id FROM node_stats_poll_cursors WHERE node_id=$1", node).Scan(&committed)
			if index >= len(observations) || err != nil || committed != observations[index] || ack != ackOf(committed) {
				t.Error("POST did not acknowledge the committed observation")
				w.WriteHeader(http.StatusConflict)
				return
			}
			if index == 0 {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	agent.TLS, err = mtls.Server(server.CertFile, server.KeyFile, server.CAFile)
	if err != nil {
		t.Fatal("initialize fixture mTLS")
	}
	agent.StartTLS()
	defer agent.Close()
	insertPollFixture(t, ctx, pool, user, fleet.PollNode{ID: node, Address: agent.Listener.Addr().String()})
	if _, err := pool.Exec(ctx, "UPDATE users SET traffic_limit_strategy='day', created_at=$2 WHERE id=$1", user, slot.Add(-time.Hour)); err != nil {
		t.Fatal("set cutover fixture strategy", err)
	}
	// Synthetic public rows after the BullMQ reset and its resume effect. The
	// old writer has no row in the Go-private traffic_reset_windows table.
	if _, err := pool.Exec(ctx, `INSERT INTO user_traffic(user_id,used_traffic_bytes,lifetime_traffic_bytes,last_traffic_reset_at)
		VALUES($1,0,1000,$2)`, user, legacyReset); err != nil {
		t.Fatal("seed legacy reset outcome", err)
	}

	start := func() *river.Client[pgx.Tx] {
		t.Helper()
		r := pollTestRuntime(pool)
		r.logger = logger
		r.statsGate = make(chan struct{}, 1)
		r.writers, err = newUserManagementWriter(pool, settings.Notifications{WebhookURLs: []string{agent.URL}}, logger)
		if err != nil {
			t.Fatal("initialize cutover writers", err)
		}
		client, err := scheduleClient(pool, logger, r)
		if err != nil {
			t.Fatal("initialize River fixture", err)
		}
		if err := client.Start(ctx); err != nil {
			t.Fatal("start River fixture", err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := client.StopAndCancel(stop); err != nil {
				t.Error("stop River fixture", err)
			}
		})
		return client
	}
	run := func(t *testing.T, client *river.Client[pgx.Tx], name string, at time.Time) {
		t.Helper()
		jobCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		// A second row with the same original args exercises the worker
		// replay independently of the scheduler producer's unique key.
		inserted, err := client.Insert(jobCtx, scheduledOperation{Name: name, ScheduledAt: at}, &river.InsertOpts{Queue: scheduleQueue})
		if err != nil {
			t.Fatal("enqueue cutover job", err)
		}
		for {
			job, err := client.JobGet(jobCtx, inserted.Job.ID)
			if err != nil {
				t.Fatal("read cutover job", err)
			}
			if job.State == rivertype.JobStateCompleted {
				return
			}
			if len(job.Errors) > 0 || job.State == rivertype.JobStateCancelled {
				t.Fatalf("cutover job %s in %s after %d attempts", name, job.State, job.Attempt)
			}
			select {
			case <-jobCtx.Done():
				t.Fatalf("cutover job %s did not complete", name)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	type accounting struct {
		used, lifetime, history, nodeHistory int64
		resetAt                              time.Time
		receipt                              uuid.UUID
	}
	read := func(t *testing.T) (a accounting) {
		t.Helper()
		err := pool.QueryRow(ctx, `SELECT t.used_traffic_bytes,t.lifetime_traffic_bytes,t.last_traffic_reset_at,c.observation_id,
			(SELECT COALESCE(sum(bytes_in+bytes_out),0) FROM node_user_usage_history WHERE node_id=$2 AND user_id=$1),
			(SELECT COALESCE(sum(upload_bytes+download_bytes),0) FROM node_usage_history WHERE node_id=$2)
			FROM user_traffic t CROSS JOIN node_stats_poll_cursors c WHERE t.user_id=$1 AND c.node_id=$2`, user, node).
			Scan(&a.used, &a.lifetime, &a.resetAt, &a.receipt, &a.history, &a.nodeHistory)
		if err != nil {
			t.Fatal("read cutover accounting", err)
		}
		return a
	}

	beforeRestart := start()
	run(t, beforeRestart, "node-stats-poll", firstStatsSlot)
	if a := read(t); a.used != 41 || a.lifetime != 1041 || a.history != 41 || a.nodeHistory != 41 || a.receipt != observations[0] ||
		!a.resetAt.Equal(legacyReset) || gets.Load() != 1 || posts.Load() != 1 {
		t.Fatalf("first post-reset observation was not committed exactly once: used=%d lifetime=%d history=%d/%d GET=%d POST=%d",
			a.used, a.lifetime, a.history, a.nodeHistory, gets.Load(), posts.Load())
	}
	if err := beforeRestart.Stop(ctx); err != nil {
		t.Fatal("stop first River worker", err)
	}
	restarted := start()
	run(t, restarted, "reset-traffic-daily", slot)
	afterLegacyReplay := read(t)

	t.Run("stats ACK survives scheduler restart", func(t *testing.T) {
		run(t, restarted, "node-stats-poll", firstStatsSlot)
		if gets.Load() != 1 || posts.Load() != 1 {
			t.Fatal("replaying the committed stats slot contacted the agent")
		}
		run(t, restarted, "node-stats-poll", nextStatsSlot)
		a := read(t)
		if a.receipt != observations[1] || a.used != afterLegacyReplay.used+13 || a.lifetime != 1054 ||
			a.history != 54 || a.nodeHistory != 54 || gets.Load() != 2 || posts.Load() != 2 {
			t.Fatalf("ACK replay or next delta is incorrect: used=%d lifetime=%d history=%d/%d GET=%d POST=%d",
				a.used, a.lifetime, a.history, a.nodeHistory, gets.Load(), posts.Load())
		}
	})
	afterACK := read(t)
	resetNotifications := func(t *testing.T) (int, int64) {
		t.Helper()
		var count int
		var previous int64
		if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(max((args->>'previousUsedBytes')::bigint),0)
			FROM panel.river_job WHERE kind='user_notification'
			AND args->>'userId'=$1 AND args->>'event'='user.traffic-reset'`, user.String()).Scan(&count, &previous); err != nil {
			t.Fatal("read cutover reset effects", err)
		}
		return count, previous
	}
	t.Run("a completed River reset slot is idempotent", func(t *testing.T) {
		run(t, restarted, "reset-traffic-daily", slot)
		if a := read(t); a != afterACK {
			t.Fatalf("River replay changed the post-ACK counter from %d to %d", afterACK.used, a.used)
		}
	})
	t.Run("a completed BullMQ reset slot preserves later traffic", func(t *testing.T) {
		resetEvents, _ := resetNotifications(t)
		if afterLegacyReplay.used != 41 || !afterLegacyReplay.resetAt.Equal(legacyReset) || afterACK.used != 54 || resetEvents != 0 {
			t.Fatalf("River repeated the completed BullMQ window: usage before replay=41 after replay=%d after next ACK=%d (want 54), duplicate reset notifications=%d",
				afterLegacyReplay.used, afterACK.used, resetEvents)
		}
	})

	nextReset := slot.AddDate(0, 0, 1)
	t.Run("the next calendar slot resets once", func(t *testing.T) {
		run(t, restarted, "reset-traffic-daily", nextReset)
		a := read(t)
		count, previous := resetNotifications(t)
		if a.used != 0 || a.lifetime != 1054 || a.history != 54 || a.nodeHistory != 54 || a.receipt != afterACK.receipt ||
			!a.resetAt.Equal(nextReset) || count != 1 || previous != 54 {
			t.Fatalf("next slot: used=%d lifetime=%d history=%d/%d notifications=%d previous=%d",
				a.used, a.lifetime, a.history, a.nodeHistory, count, previous)
		}
		run(t, restarted, "reset-traffic-daily", nextReset)
		count, previous = resetNotifications(t)
		if read(t) != a || count != 1 || previous != 54 {
			t.Fatal("retry of the next slot changed accounting or duplicated the notification")
		}
	})

	t.Run("an operator reset at the slot boundary keeps later bytes", func(t *testing.T) {
		manualAt := nextReset.AddDate(0, 0, 1)
		w, err := newUserManagementWriter(pool, settings.Notifications{}, logger)
		if err != nil {
			t.Fatal("initialize manual reset fixture", err)
		}
		manual := users.NewUserWriter(pool, userUpdateEffects{nodes: w.nodes, notifications: w.notifications, logger: logger}, kernel.FixedClock(manualAt))
		add := func(bytes int64) {
			t.Helper()
			if _, err := pool.Exec(ctx, `UPDATE user_traffic SET used_traffic_bytes=used_traffic_bytes+$2,
				lifetime_traffic_bytes=lifetime_traffic_bytes+$2 WHERE user_id=$1`, user, bytes); err != nil {
				t.Fatal("write synthetic usage", err)
			}
		}
		add(7)
		if _, err := manual.ResetTraffic(ctx, user); err != nil {
			t.Fatal("perform explicit reset", err)
		}
		if a := read(t); a.used != 0 || a.lifetime != 1061 || !a.resetAt.Equal(manualAt) {
			t.Fatal("manual reset did not apply independently")
		}
		add(19)
		credited := read(t)
		run(t, restarted, "reset-traffic-daily", manualAt)
		count, previous := resetNotifications(t)
		if a := read(t); a != credited || a.used != 19 || a.lifetime != 1080 || count != 1 || previous != 54 {
			t.Fatalf("calendar reset repeated the manual boundary reset: used=%d lifetime=%d notifications=%d",
				a.used, a.lifetime, count)
		}
	})
}
