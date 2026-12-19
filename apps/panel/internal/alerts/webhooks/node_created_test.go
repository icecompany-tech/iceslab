package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

func TestNodeNotificationConfiguration(t *testing.T) {
	q, err := NewQueue(nil, settings.Notifications{TelegramToken: "fixture", TelegramChat: "fixture"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := q.EnqueueNodeCreated(t.Context(), nil, uuid.New(), "node"); err != nil {
		t.Fatal(err)
	}
	var sink receivers
	srv := httptest.NewServer(&sink)
	defer srv.Close()
	signed := nodeCreatedDelivery{Recipient: webhook.DestinationID(srv.URL), SignatureRequired: true}
	job := &river.Job[nodeCreatedDelivery]{Args: signed}
	for _, s := range []*webhook.Sender{webhook.New([]string{srv.URL}, ""), webhook.New(nil, "test-key")} {
		w := nodeCreatedWorker{hooks: s}
		var snooze *rivertype.JobSnoozeError
		if err := w.Work(t.Context(), job); !errors.As(err, &snooze) {
			t.Fatalf("expected snoozed delivery, got %v", err)
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.all) != 0 {
		t.Fatal("unexpected delivery")
	}
}

func notificationDB(t *testing.T, env, name string) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skipf("requires dedicated loopback %s", name)
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/"+name {
		t.Fatal("expected dedicated loopback database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open node notification test database")
	}
	t.Cleanup(db.Close)
	var fresh bool
	if err = db.QueryRow(ctx, "SELECT current_database()=$1 AND to_regnamespace('panel') IS NULL", name).Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected empty test database")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err = schema.UpMemberships(ctx, db, logger); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestNodeCreationRiverDelivery(t *testing.T) {
	db := notificationDB(t, "NODE_NOTIFICATION_TEST_DATABASE_URL", "iceslab_node_notification_test")
	ctx := t.Context()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var sink receivers
	srv := httptest.NewServer(&sink)
	defer srv.Close()
	cfg := settings.Notifications{WebhookURLs: []string{srv.URL + "/a", srv.URL + "/b"}, WebhookSecret: "node-created-fixture", TelegramToken: "fixture", TelegramChat: "fixture"}
	producer, err := NewQueue(db, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	const name = "fixture <west>"
	enqueue := func(commit bool) {
		t.Helper()
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err = producer.EnqueueNodeCreated(ctx, tx, id, name); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	count := func(expected int) {
		t.Helper()
		var total, matching int
		if err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE kind='node_created_notification' AND queue='notifications' AND args->>'nodeId'=$1 AND args->>'nodeName'=$2 AND args->'signatureRequired'='true'::jsonb AND (args - 'signatureRequired' - 'recipient' - 'nodeId' - 'nodeName')='{}'::jsonb) FROM panel.river_job`, id.String(), name).Scan(&total, &matching); err != nil {
			t.Fatal(err)
		}
		if total != expected || matching != expected {
			t.Fatalf("expected %d matching deliveries, got %d/%d", expected, matching, total)
		}
	}
	enqueue(false)
	count(0)
	enqueue(true)
	count(2)
	w := &deliveryWorker{hooks: webhook.New(cfg.WebhookURLs, cfg.WebhookSecret)}
	client, err := workerClient(db, logger, w)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer stopNotificationTestWorker(t, client)
	awaitNotificationTest(t, func() bool {
		var completed int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE state='completed'").Scan(&completed); err != nil {
			t.Fatal(err)
		}
		return completed == 2
	})
	sink.mu.Lock()
	defer sink.mu.Unlock()
	paths := map[string]int{}
	for _, c := range sink.all {
		paths[c.path]++
		want := fmt.Sprintf(`{"event":"node.created","timestamp":%s,"data":{"nodeId":"%s","nodeName":"%s"}}`, c.stamp, id, name)
		mac := hmac.New(sha256.New, []byte(cfg.WebhookSecret))
		_, _ = io.WriteString(mac, c.stamp+"."+want)
		if c.event != nodeCreatedEvent || c.body != want || c.signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("invalid node creation event or signature")
		}
	}
	if len(paths) != 2 || paths["/a"] != 1 || paths["/b"] != 1 {
		t.Fatal("unexpected recipients or delivery counts")
	}
}
