package webhooks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

type profileReplayReceipt struct {
	Event     string
	ProfileID string
}

type profileReplayReceiver struct {
	mu             sync.Mutex
	attempts       int
	attemptsByKey  map[string]int
	effects        map[string]int
	first          chan struct{}
	once           sync.Once
}

func (r *profileReplayReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return
	}
	var envelope struct {
		Event string `json:"event"`
		Data  struct {
			ProfileID string `json:"profileId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return
	}
	receipt := profileReplayReceipt{Event: envelope.Event, ProfileID: envelope.Data.ProfileID}
	key := receipt.Event + ":" + receipt.ProfileID
	r.mu.Lock()
	r.attempts++
	if r.attemptsByKey == nil {
		r.attemptsByKey = make(map[string]int)
	}
	if r.effects == nil {
		r.effects = make(map[string]int)
	}
	r.attemptsByKey[key]++
	if r.effects[key] == 0 {
		r.effects[key] = 1
	}
	attempt := r.attempts
	r.mu.Unlock()
	if attempt == 1 {
		r.once.Do(func() { close(r.first) })
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, _, err := hijacker.Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func profileReplayDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("PROFILE_CREATED_RIVER_REPLAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback iceslab_profile_created_replay_test database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_profile_created_replay_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected a dedicated IPv4 loopback profile replay database")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open profile replay database")
	}
	t.Cleanup(db.Close)
	var fresh bool
	if err := db.QueryRow(t.Context(), `SELECT current_database() = 'iceslab_profile_created_replay_test' AND to_regnamespace('panel') IS NULL`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected a fresh profile replay database")
	}
	if err := schema.UpMemberships(t.Context(), db, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal("bootstrap River schema")
	}
	return db
}

func TestProfileCreatedRiverReplayAfterLostResponseAndWorkerRestart(t *testing.T) {
	db := profileReplayDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	receiver := &profileReplayReceiver{first: make(chan struct{})}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	const secret = "profile-created-replay-fixture"
	cfg := settings.Notifications{WebhookURLs: []string{server.URL}, WebhookSecret: secret}
	producer, err := NewQueue(db, cfg, logger)
	if err != nil {
		t.Fatal("create profile notification producer")
	}
	profileID := uuid.New()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal("begin profile notification enqueue")
	}
	if err := producer.EnqueueProfileCreated(ctx, tx, profileID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("enqueue profile notification")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit profile notification")
	}

	w := &deliveryWorker{hooks: webhook.New(cfg.WebhookURLs, cfg.WebhookSecret)}
	first, err := workerClient(db, logger, w)
	if err != nil {
		t.Fatal("create first profile worker")
	}
	if err := first.Start(ctx); err != nil {
		t.Fatal("start first profile worker")
	}
	select {
	case <-receiver.first:
	case <-ctx.Done():
		t.Fatal("first delivery was not observed")
	}
	stopNotificationTestWorker(t, first)

	second, err := workerClient(db, logger, &deliveryWorker{hooks: webhook.New(cfg.WebhookURLs, cfg.WebhookSecret)})
	if err != nil {
		t.Fatal("create restarted profile worker")
	}
	if err := second.Start(ctx); err != nil {
		t.Fatal("start restarted profile worker")
	}
	defer stopNotificationTestWorker(t, second)

	awaitNotificationTest(t, func() bool {
		var state string
		var attempt, errorsCount, jobs int
		if err := db.QueryRow(ctx, `
			SELECT state, attempt, coalesce(cardinality(errors), 0), count(*) OVER ()
			FROM panel.river_job
			WHERE kind='profile_created_notification' AND args->>'profileId'=$1`, profileID.String()).Scan(&state, &attempt, &errorsCount, &jobs); err != nil {
			t.Fatal("read replayed profile job")
		}
		return state == "completed" && attempt == 2 && errorsCount == 1 && jobs == 1
	})

	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if receiver.attempts != 2 {
		t.Fatalf("River attempts=%d, want 2 after lost response and restart", receiver.attempts)
	}
	key := profileCreatedEvent + ":" + profileID.String()
	if receiver.attemptsByKey[key] != 2 {
		t.Fatalf("receiver attempts for profile effect=%d, want 2", receiver.attemptsByKey[key])
	}
	if len(receiver.effects) != 1 || receiver.effects[key] != 1 {
		t.Fatalf("deduplicated effects=%d/%d, want 1/1", len(receiver.effects), receiver.effects[key])
	}
}
