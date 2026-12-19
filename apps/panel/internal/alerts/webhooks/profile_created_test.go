package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

func TestProfileCreatedRequiresOriginalReceiverAndSigningPolicy(t *testing.T) {
	cfg := settings.Notifications{TelegramToken: "fixture", TelegramChat: "fixture"}
	q, err := NewQueue(nil, cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err = q.EnqueueProfileCreated(t.Context(), nil, uuid.New()); err != nil {
		t.Fatal(err)
	}
	var sink receivers
	srv := httptest.NewServer(&sink)
	defer srv.Close()
	job := &river.Job[profileCreatedDelivery]{Args: profileCreatedDelivery{Recipient: webhook.DestinationID(srv.URL), SignatureRequired: true}}
	for _, sender := range []*webhook.Sender{webhook.New([]string{srv.URL}, ""), webhook.New([]string{srv.URL + "/replacement"}, "key")} {
		w := profileCreatedWorker{hooks: sender}
		var wait *rivertype.JobSnoozeError
		if err := w.Work(t.Context(), job); !errors.As(err, &wait) {
			t.Fatal("expected delay for incomplete configuration")
		}
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.all) != 0 {
		t.Fatal("sent profile event without original destination and required signature")
	}
}

func TestProfileCreationRiverDelivery(t *testing.T) {
	db := notificationDB(t, "PROFILE_NOTIFICATION_TEST_DATABASE_URL", "iceslab_profile_notification_test")
	ctx := t.Context()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	var sink receivers
	srv := httptest.NewServer(&sink)
	defer srv.Close()
	cfg := settings.Notifications{WebhookURLs: []string{srv.URL + "/a", srv.URL + "/b"}, WebhookSecret: "profile-fixture-signature", TelegramToken: "fixture", TelegramChat: "fixture"}
	q, err := NewQueue(db, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	profileID := uuid.New()
	aborted := errors.New("abort profile write")
	insert := func(commit bool) error {
		return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if e := q.EnqueueProfileCreated(ctx, tx, profileID); e != nil {
				return e
			}
			if !commit {
				return aborted
			}
			return nil
		})
	}
	if err = insert(false); !errors.Is(err, aborted) {
		t.Fatal("rollback fixture failed")
	}
	var n int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job").Scan(&n); err != nil || n != 0 {
		t.Fatal("delivery survived rollback")
	}
	if err = insert(true); err != nil {
		t.Fatal(err)
	}
	var match int
	if err = db.QueryRow(ctx, `SELECT count(*),count(DISTINCT args->>'recipient') FILTER(WHERE kind='profile_created_notification' AND queue='notifications' AND args->>'profileId'=$1 AND args->>'recipient'=ANY($2::text[]) AND args->'signatureRequired'='true'::jsonb AND (args-'recipient'-'signatureRequired'-'profileId')='{}'::jsonb) FROM panel.river_job`, profileID.String(), []string{webhook.DestinationID(cfg.WebhookURLs[0]), webhook.DestinationID(cfg.WebhookURLs[1])}).Scan(&n, &match); err != nil || n != 2 || match != 2 {
		t.Fatal("expected two ID-only jobs addressed to original receivers")
	}
	w := &deliveryWorker{hooks: webhook.New([]string{srv.URL + "/new", srv.URL + "/b", srv.URL + "/a"}, cfg.WebhookSecret)}
	client, err := workerClient(db, logger, w)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer stopNotificationTestWorker(t, client)
	awaitNotificationTest(t, func() bool {
		var done int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE state='completed'").Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done == 2
	})
	sink.mu.Lock()
	defer sink.mu.Unlock()
	paths := map[string]int{}
	for _, c := range sink.all {
		paths[c.path]++
		want := fmt.Sprintf(`{"event":"profile.created","timestamp":%s,"data":{"profileId":"%s"}}`, c.stamp, profileID)
		mac := hmac.New(sha256.New, []byte(cfg.WebhookSecret))
		_, _ = io.WriteString(mac, c.stamp+"."+want)
		if c.event != profileCreatedEvent || c.body != want || c.signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("incorrect profile.created payload or signature")
		}
	}
	if len(paths) != 2 || paths["/a"] != 1 || paths["/b"] != 1 {
		t.Fatal("unexpected recipient after worker configuration change")
	}
}
