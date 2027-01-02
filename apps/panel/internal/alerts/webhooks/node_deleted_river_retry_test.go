package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

// TestNodeDeletedRiverRetry is an opt-in end-to-end River check. It needs a
// fresh loopback database because schema.UpMemberships owns the panel schema.
// Use a separate database from TestRiverPersistsIndependentNotificationOutcomes
// when running the whole package.
func TestNodeDeletedRiverRetry(t *testing.T) {
	dsn := os.Getenv("NODE_DELETED_RIVER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback NODE_DELETED_RIVER_TEST_DATABASE_URL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Fragment != "" || (u.RawQuery != "" && u.RawQuery != "sslmode=disable") || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_notifications_test" {
		t.Fatal("expected a dedicated loopback iceslab_notifications_test database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open node deleted River test database")
	}
	t.Cleanup(db.Close)
	var database string
	if err := db.QueryRow(ctx, "select current_database()").Scan(&database); err != nil || database != "iceslab_notifications_test" {
		t.Fatal("check node deleted River test database")
	}
	var fresh bool
	if err := db.QueryRow(ctx, "select to_regnamespace('panel') is null").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected a fresh node deleted River test database")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := schema.UpMemberships(ctx, db, logger); err != nil {
		t.Fatal(err)
	}

	const secret = "node-deleted-river-signing-key"
	id := uuid.New()
	var mu sync.Mutex
	var receipts []receipt
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			t.Errorf("read webhook body: %v", readErr)
		}
		stamp := r.Header.Get("X-Iceslab-Timestamp")
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = io.WriteString(mac, stamp+".")
		_, _ = mac.Write(body)
		if r.Header.Get("X-Iceslab-Event") != "node.deleted" || r.Header.Get("Content-Type") != "application/json" || !hmac.Equal([]byte(r.Header.Get("X-Iceslab-Signature")), []byte(hex.EncodeToString(mac.Sum(nil)))) {
			t.Errorf("invalid node.deleted request")
		}
		var envelope struct {
			Event string `json:"event"`
			Data  struct {
				NodeID uuid.UUID `json:"nodeId"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil || envelope.Event != "node.deleted" || envelope.Data.NodeID != id {
			t.Errorf("invalid node.deleted payload")
		}
		mu.Lock()
		calls++
		receipts = append(receipts, receipt{path: r.URL.Path, event: r.Header.Get("X-Iceslab-Event"), body: string(body), stamp: stamp, signature: r.Header.Get("X-Iceslab-Signature")})
		attempt := calls
		mu.Unlock()
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	cfg := settings.Notifications{WebhookURLs: []string{server.URL}, WebhookSecret: secret}
	producer, err := NewQueue(db, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := producer.EnqueueNodeDeleted(ctx, tx, id); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	w := &deliveryWorker{hooks: webhook.New(cfg.WebhookURLs, cfg.WebhookSecret)}
	client, err := workerClient(db, logger, w)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer stopNotificationTestWorker(t, client)
	awaitNotificationTest(t, func() bool {
		var state string
		var attempt, errorsCount int
		if err := db.QueryRow(ctx, `select state, attempt, coalesce(cardinality(errors), 0)
			from panel.river_job where kind='node_deleted_notification'`).Scan(&state, &attempt, &errorsCount); err != nil {
			t.Fatal(err)
		}
		return state == "completed" && attempt == 2 && errorsCount == 1
	})
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || len(receipts) != 2 {
		t.Fatalf("delivery attempts=%d receipts=%d, want 2", calls, len(receipts))
	}
	for _, got := range receipts {
		if got.event != "node.deleted" || got.path != "/" {
			t.Fatal("unexpected node.deleted delivery")
		}
	}
}
